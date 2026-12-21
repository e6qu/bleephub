package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

var errRepoOwnerBusy = errors.New("repository namespace is busy")

// BeginRepoOwnerMutation serializes namespace changes for each owner across
// replicas and protects object-store cleanup in local SQLite deployments.
// Shared replicas refresh while holding the lease to see completed operations.
func (st *Store) BeginRepoOwnerMutation(owners ...string) (func(), error) {
	return st.beginRepoOwnerMutation(false, owners...)
}

// BeginAccountDeletion reserves the login before recovery or cleanup can touch
// its bytes. The local reservation also covers repository initialization when
// that path does not need a database lease.
func (st *Store) BeginAccountDeletion(owner string) (func(), error) {
	key := FoldName(owner)
	st.Mu.Lock()
	if st.accountDeletions[key] || st.repoInitializations[key] > 0 {
		st.Mu.Unlock()
		return nil, errRepoOwnerBusy
	}
	if st.accountDeletions == nil {
		st.accountDeletions = make(map[string]bool)
	}
	st.accountDeletions[key] = true
	st.Mu.Unlock()
	releaseLocal := func() {
		st.Mu.Lock()
		delete(st.accountDeletions, key)
		st.Mu.Unlock()
	}
	release, err := st.beginRepoOwnerMutation(true, owner)
	if err != nil {
		releaseLocal()
		return nil, err
	}
	return func() {
		release()
		releaseLocal()
	}, nil
}

func (st *Store) beginRepoOwnerMutation(includeExclusive bool, owners ...string) (func(), error) {
	st.Mu.RLock()
	persist := st.Persist
	st.Mu.RUnlock()
	if persist == nil || !includeExclusive && !st.usesRepoOwnerLease(persist) {
		return func() {}, nil
	}
	release, err := st.acquireRepoOwnerLease(persist, owners...)
	if err != nil {
		return nil, err
	}
	if err := st.RefreshFromPersistenceIfStale(); err != nil {
		release()
		return nil, err
	}
	if err := st.recoverRepoOwners(owners...); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (st *Store) usesRepoOwnerLease(persist *Persistence) bool {
	return persist != nil && (!persist.OwnedExclusively() || st.renameNeedsSlowMove())
}

func (st *Store) RepositoryRecoveryEnabled() bool {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	return st.usesRepoOwnerLease(st.Persist)
}

// RetryRepositoryRecovery is called by the maintenance loop. An operation
// holding the owner lease is still working, so its intent is left alone.
func (st *Store) RetryRepositoryRecovery() error {
	st.Mu.RLock()
	persist := st.Persist
	st.Mu.RUnlock()
	if !st.usesRepoOwnerLease(persist) {
		return nil
	}
	owners := make(map[string]bool)
	var errs []error
	retry := func(names ...string) {
		release, err := st.BeginRepoOwnerMutation(names...)
		if err == nil {
			release()
		} else if !errors.Is(err, errRepoOwnerBusy) {
			errs = append(errs, err)
		}
	}
	renames, err := persist.List(PendingRenamesBucket)
	if err != nil {
		return err
	}
	for _, raw := range renames {
		var rename PendingRename
		if err := LoadJSON(raw, &rename); err != nil {
			errs = append(errs, err)
			continue
		}
		from, _, _ := strings.Cut(rename.From, "/")
		to, _, _ := strings.Cut(rename.To, "/")
		retry(from, to)
	}
	deletions, err := persist.List(PendingDeletionsBucket)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for key := range deletions {
		_, name, _ := strings.Cut(key, ":")
		owner, _, _ := strings.Cut(name, "/")
		if owner != "" {
			owners[FoldName(owner)] = true
		}
	}
	for owner := range owners {
		retry(owner)
	}
	return errors.Join(errs...)
}

func (st *Store) acquireRepoOwnerLease(persist *Persistence, owners ...string) (func(), error) {
	keys := make([]string, 0, len(owners))
	for _, owner := range owners {
		if owner == "" {
			return nil, errors.New("repository owner is required")
		}
		keys = append(keys, "repositories/owner/"+FoldName(owner))
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	token := uuid.NewString()
	const ttl = 5 * time.Minute
	held := keys[:0]
	releaseHeld := func() {
		for _, key := range held {
			if err := persist.ReleaseLock(key, token); err != nil {
				st.Logger.Warn().Str("key", key).Err(err).Msg("release repository owner lease")
			}
		}
	}
	for _, key := range keys {
		acquired, err := persist.AcquireLock(key, token, ttl)
		if err != nil || !acquired {
			releaseHeld()
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%s: %w", key, errRepoOwnerBusy)
		}
		held = append(held, key)
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(ttl / 5)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				for _, key := range held {
					if err := persist.renewRepoOwnerLease(key, token, ttl); err != nil {
						st.Logger.Warn().Str("key", key).Err(err).Msg("renew repository owner lease")
					}
				}
			case <-done:
				return
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
		releaseHeld()
	}, nil
}

func (p *Persistence) renewRepoOwnerLease(key, token string, ttl time.Duration) error {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	now := time.Now().UnixNano()
	result, err := p.Db.Exec("UPDATE locks SET expires_at = ? WHERE name = ? AND owner = ? AND expires_at > ?", now+ttl.Nanoseconds(), key, token, now)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return errRepoOwnerBusy
	}
	return nil
}
