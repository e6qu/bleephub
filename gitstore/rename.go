package gitstore

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/e6qu/bleephub/gitstore/objstore"
)

// PrepareRename freezes manifest writes at oldFull before copying a consistent
// snapshot. Readers can continue using it while the caller publishes its
// metadata. The caller must delete the old prefix after publication or cancel
// the fence if publication fails.
func (s *Store) PrepareRename(oldFull, newFull string) error {
	if oldFull == newFull {
		return s.CopyRepository(oldFull, newFull)
	}
	if err := s.setRenameTarget(oldFull, newFull, false); err != nil {
		return err
	}
	return s.CopyRepository(oldFull, newFull)
}

// CancelRename lets the source accept writes again after an unpublished move.
// The target name scopes cancellation to this move.
func (s *Store) CancelRename(oldFull, newFull string) error {
	return s.setRenameTarget(oldFull, newFull, true)
}

func (s *Store) setRenameTarget(oldFull, newFull string, cancel bool) error {
	for _, name := range []string{oldFull, newFull} {
		if err := ValidateRepoStorageFullName(name); err != nil {
			return err
		}
	}
	ctx := s.shared.baseContext()
	key := s.repositoryPrefix(oldFull) + manifestName
	for attempt := range commitAttempts {
		if attempt != 0 {
			if err := pause(ctx, attempt); err != nil {
				return err
			}
		}
		data, info, err := s.shared.getAll(ctx, key)
		if errors.Is(err, objstore.ErrNotFound) {
			if cancel {
				return nil
			}
			return fmt.Errorf("%s: %w", oldFull, ErrNoManifest)
		}
		if err != nil {
			return err
		}
		held, err := decodeManifest(data)
		if err != nil {
			return err
		}
		if cancel {
			if held.RenameTarget != newFull {
				return nil
			}
			held.RenameTarget = ""
		} else {
			if held.RenameTarget == newFull {
				return nil
			}
			if held.RenameTarget != "" {
				return ErrRepositoryRenaming
			}
			held.RenameTarget = newFull
		}
		held.Sequence, err = nextManifestCounter(held.Sequence, "sequence")
		if err != nil {
			return err
		}
		data, err = held.encode()
		if err != nil {
			return err
		}
		_, err = s.shared.put(ctx, storeWriteTimeout, key, bytes.NewReader(data), int64(len(data)), objstore.IfVersion(info.Version))
		if !errors.Is(err, objstore.ErrConditionNotMet) {
			return err
		}
	}
	return fmt.Errorf("%s: %w", oldFull, ErrCommitContended)
}
