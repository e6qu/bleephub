package gitstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/e6qu/bleephub/gitstore/objstore"
)

type renameFence uint8

const (
	fenceExisting renameFence = iota
	fenceIfAbsent
	clearFence
)

// PrepareRename fences manifest writes to the source repository and its
// materialized submodules before copying. The caller serializes namespace
// changes, including creation of new submodule repositories, until it
// publishes the destination and removes the source or cancels the move.
func (s *Store) PrepareRename(oldFull, newFull string) error {
	return s.prepareRename(oldFull, newFull, fenceExisting)
}

// PrepareOptionalRename also fences a missing source using a conditional
// creation. This lets a caller move a repository with a lazily created wiki.
// An initializer that wins the same conditional write is copied normally.
func (s *Store) PrepareOptionalRename(oldFull, newFull string) error {
	return s.prepareRename(oldFull, newFull, fenceIfAbsent)
}

func (s *Store) prepareRename(oldFull, newFull string, mode renameFence) error {
	if err := validateMoveNames(oldFull, newFull); err != nil {
		return err
	}
	if oldFull == newFull {
		return s.copyRepositoryTree(oldFull, newFull, false)
	}
	existed, err := s.setRenameTarget(s.repositoryPrefix(oldFull), newFull, mode)
	if err != nil || !existed {
		return err
	}
	return s.copyRepositoryTree(oldFull, newFull, true)
}

// CancelRename releases fences after an unpublished move. The target scopes
// cancellation to this move. The caller removes the abandoned destination.
func (s *Store) CancelRename(oldFull, newFull string) error {
	if err := validateMoveNames(oldFull, newFull); err != nil {
		return err
	}
	if oldFull == newFull {
		return nil
	}
	oldPrefix := s.repositoryPrefix(oldFull)
	modules, listErr := s.modulePaths(s.shared.baseContext(), oldPrefix)
	var failures []error
	for _, module := range modules {
		if _, err := s.setRenameTarget(oldPrefix+module, newFull+"/"+module, clearFence); err != nil {
			failures = append(failures, err)
		}
	}
	// An inaccessible child keeps the cleanup intent pending. The root can
	// still accept writes while that child awaits recovery.
	_, rootErr := s.setRenameTarget(oldPrefix, newFull, clearFence)
	return errors.Join(append(failures, listErr, rootErr)...)
}

func validateMoveNames(oldFull, newFull string) error {
	return errors.Join(ValidateRepoStorageFullName(oldFull), ValidateRepoStorageFullName(newFull))
}

// modulePaths discovers materialized repositories without listing the root's
// live packs. Names may contain directories, and modules may have modules.
func (s *Store) modulePaths(ctx context.Context, prefix string) ([]string, error) {
	var modules []string
	var invalid string
	err := s.shared.list(ctx, prefix+"modules/", func(entry objstore.Entry) {
		name, found := strings.CutPrefix(entry.Key, prefix+"modules/")
		name, manifest := strings.CutSuffix(name, "/"+manifestName)
		if !found || !manifest {
			return
		}
		if !validModuleName(name) {
			invalid = entry.Key
			return
		}
		modules = append(modules, "modules/"+name+"/")
	})
	if err != nil {
		return nil, err
	}
	if invalid != "" {
		return nil, fmt.Errorf("invalid submodule manifest path %q", invalid)
	}
	slices.Sort(modules)
	return modules, nil
}

// setRenameTarget changes a single manifest. An optional source that was
// absent gets an empty fenced manifest so a concurrent initializer must
// either lose its CAS or publish before the fence. The bool reports whether
// there is source content to copy.
func (s *Store) setRenameTarget(prefix, target string, mode renameFence) (bool, error) {
	ctx := s.shared.baseContext()
	key := prefix + manifestName
	for attempt := range commitAttempts {
		if attempt != 0 {
			if err := pause(ctx, attempt); err != nil {
				return false, err
			}
		}
		data, info, err := s.shared.getAll(ctx, key)
		if errors.Is(err, objstore.ErrNotFound) {
			switch mode {
			case clearFence:
				return false, nil
			case fenceIfAbsent:
				fence := manifest{Format: manifestFormat, Sequence: 1, Generation: rand.Text(), RenameTarget: target}
				body, err := fence.encode()
				if err != nil {
					return false, err
				}
				err = s.shared.putRenameManifest(ctx, key, body, objstore.IfAbsent())
				if errors.Is(err, objstore.ErrConditionNotMet) {
					continue
				}
				return false, err
			default:
				return false, fmt.Errorf("%s: %w", prefix, ErrNoManifest)
			}
		}
		if err != nil {
			return false, err
		}
		held, err := decodeManifest(data)
		if err != nil {
			return false, err
		}
		if mode == clearFence {
			if held.RenameTarget != target {
				return true, nil
			}
			held.RenameTarget = ""
		} else {
			if held.RenameTarget == target {
				return true, nil
			}
			if held.RenameTarget != "" {
				return false, ErrRepositoryRenaming
			}
			if held.Sequence >= math.MaxUint64-1 {
				return false, fmt.Errorf("%w: sequence needs room to cancel the rename", errManifestCounterExhausted)
			}
			held.RenameTarget = target
		}
		// An older mover could consume the last sequence with a fence. Remove
		// that fence without changing its sequence or allowing a data commit.
		if held.Sequence < math.MaxUint64 {
			held.Sequence++
		}
		data, err = held.encode()
		if err != nil {
			return false, err
		}
		err = s.shared.putRenameManifest(ctx, key, data, objstore.IfVersion(info.Version))
		if !errors.Is(err, objstore.ErrConditionNotMet) {
			return true, err
		}
	}
	return false, fmt.Errorf("%s: %w", prefix, ErrCommitContended)
}

// putRenameManifest confirms ambiguous acknowledgements using the bytes that
// this call attempted to install. A competing destination has its own fresh
// generation, so its existence alone cannot confirm publication.
func (s *storeShared) putRenameManifest(ctx context.Context, key string, body []byte, condition objstore.Condition) error {
	_, err := s.put(ctx, storeWriteTimeout, key, bytes.NewReader(body), int64(len(body)), condition)
	if err == nil {
		return nil
	}
	observed, _, readErr := s.getAll(ctx, key)
	if readErr == nil && bytes.Equal(observed, body) {
		return nil
	}
	return err
}
