package store

import (
	"fmt"
	"slices"
	"strconv"
)

// orphanedOrgRepo identifies a legacy repository row whose owner was removed
// before the repository. A replica refresh observes it without changing disk.
type orphanedOrgRepo struct {
	id, orgID       int
	owner, fullName string
}

func (st *Store) recoverOrphanedOrgRepos(org PendingDeletion, pending map[string]PendingDeletion) error {
	repos, err := st.journalOrphanedOrgRepos(org, pending)
	if err != nil {
		return err
	}
	for _, repo := range repos {
		if err := st.PurgeDeletedRepoBytes(repo.Name, repo); err != nil {
			return err
		}
	}
	return nil
}

// journalOrphanedOrgRepos atomically replaces stale metadata with an intent
// before a destructive call. The owner lease also protects the legacy prefix.
func (st *Store) journalOrphanedOrgRepos(org PendingDeletion, pending map[string]PendingDeletion) ([]PendingDeletion, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	owner := FoldName(org.Name)
	matches := func(row orphanedOrgRepo) bool {
		return row.owner == owner && (org.OrgID == 0 || org.OrgID == row.orgID)
	}
	batch := NewPersistBatch(st.Persist)
	var repos []PendingDeletion
	repaired := false
	for _, row := range st.orphanedOrgRepos {
		if !matches(row) {
			continue
		}
		repaired = true
		batch.Delete("repos", strconv.Itoa(row.id))
		key := PendingRepoDeletionKey(row.fullName)
		if _, recorded := pending[key]; recorded || st.RepoByNameLocked(row.fullName) != nil {
			continue
		}
		repo := PendingDeletion{Kind: "repo", Name: row.fullName, RepoID: row.id, StartedAt: org.StartedAt}
		batch.Put(PendingDeletionsBucket, key, repo)
		repos = append(repos, repo)
		pending[key] = repo
	}
	if !repaired {
		return nil, nil
	}
	if err := batch.Commit(); err != nil {
		return nil, err
	}
	if err := st.Persist.waitForDurableWrites(); err != nil {
		return nil, err
	}
	st.orphanedOrgRepos = slices.DeleteFunc(st.orphanedOrgRepos, matches)
	for _, repo := range repos {
		st.reserveRepoNameLocked(repo.Name)
	}
	return repos, nil
}

func (st *Store) clearDeletionIntent(key string) error {
	if err := st.Persist.Delete(PendingDeletionsBucket, key); err != nil {
		return err
	}
	return st.Persist.waitForDurableWrites()
}

// FinishUserDeletion reclaims the user's package bytes after the metadata
// commits and waits for the cleanup intent to be cleared durably.
func (st *Store) FinishUserDeletion(record PendingDeletion) error {
	return st.finishOwnerDeletion(PendingUserDeletionKey(record.Name), record)
}

func (st *Store) finishOwnerDeletion(key string, record PendingDeletion) error {
	if err := st.Persist.waitForDurableWrites(); err != nil {
		return fmt.Errorf("commit deletion metadata: %w", err)
	}
	if len(record.ObjectKeys) != 0 || len(record.LocalFiles) != 0 {
		// Legacy intents can lead the package transaction, and a reused login
		// can have live packages. Only delete paths with no live reference.
		candidates := make(map[string]bool, len(record.ObjectKeys)+len(record.LocalFiles))
		for _, path := range record.ObjectKeys {
			candidates[path] = true
		}
		for _, path := range record.LocalFiles {
			candidates[path] = true
		}
		st.Mu.RLock()
		for _, file := range st.PackageFiles {
			delete(candidates, file.StoragePath)
		}
		st.Mu.RUnlock()
		keep := func(path string) bool { return !candidates[path] }
		record.ObjectKeys = slices.DeleteFunc(record.ObjectKeys, keep)
		record.LocalFiles = slices.DeleteFunc(record.LocalFiles, keep)
	}
	if err := st.cleanupDeletedRepo(record); err != nil {
		return err
	}
	if err := st.clearDeletionIntent(key); err != nil {
		return fmt.Errorf("clear deletion intent: %w", err)
	}
	return nil
}
