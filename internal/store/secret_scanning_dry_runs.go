package store

import (
	"slices"
	"strconv"
	"time"
)

type SecretScanningDryRunResult struct {
	ID         int     `json:"id"`
	Name       string  `json:"name"`
	Version    string  `json:"custom_pattern_version"`
	Status     string  `json:"status"`
	MatchCount int     `json:"match_count"`
	Reason     *string `json:"reason"`
}

type SecretScanningDryRun struct {
	ID         int                          `json:"dry_run_id"`
	Status     string                       `json:"status"`
	RepoCount  int                          `json:"total_repos"`
	StartedAt  *time.Time                   `json:"started_at"`
	FinishedAt *time.Time                   `json:"finished_at"`
	Patterns   []SecretScanningDryRunResult `json:"patterns"`
	Scope      string                       `json:"-"`
	QueuedAt   time.Time                    `json:"-"`
}

type secretScanningDryRunRecord struct {
	SecretScanningDryRun
	Scope    string
	QueuedAt time.Time
}

const secretScanningDryRunTimeout = 10 * time.Minute

func (run SecretScanningDryRun) active(now time.Time) bool {
	return (run.Status == "pending" || run.Status == "in_progress") &&
		now.Sub(run.QueuedAt) < secretScanningDryRunTimeout
}

type SecretScanningDryRunPattern struct {
	ID      int    `json:"pattern_id"`
	Version string `json:"custom_pattern_version"`
}

func (run SecretScanningDryRun) effectiveStatus(now time.Time) (string, *time.Time) {
	if (run.Status == "pending" || run.Status == "in_progress") && !run.active(now) {
		finished := run.QueuedAt.Add(secretScanningDryRunTimeout)
		return "failed", &finished
	}
	return run.Status, run.FinishedAt
}

func (st *Store) latestSecretScanningPatternDryRunsLocked(scope string) map[int]*SecretScanningPatternDryRun {
	out := make(map[int]*SecretScanningPatternDryRun)
	now := st.CurrentTime()
	for _, run := range st.SecretScanningDryRuns {
		if run.Scope != scope {
			continue
		}
		status, finished := run.effectiveStatus(now)
		for _, result := range run.Patterns {
			if prev := out[result.ID]; prev == nil || prev.ID < run.ID {
				out[result.ID] = &SecretScanningPatternDryRun{ID: run.ID, Status: status,
					MatchCount: result.MatchCount, StartedAt: run.StartedAt, FinishedAt: finished}
			}
		}
	}
	return out
}

func (st *Store) saveSecretScanningDryRunLocked(run SecretScanningDryRun) {
	if st.Persist != nil {
		st.Persist.MustPut("secret_scanning_dry_runs", strconv.Itoa(run.ID), secretScanningDryRunRecord{run, run.Scope, run.QueuedAt})
	}
	st.SecretScanningDryRuns[run.ID] = run
}

func (st *Store) CreateSecretScanningDryRun(scope string, repoCount int, specs []SecretScanningDryRunPattern) (int, []*SecretScanningCustomPattern, map[int]string) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	patterns := make([]*SecretScanningCustomPattern, 0, len(specs))
	results := make([]SecretScanningDryRunResult, 0, len(specs))
	failures := make(map[int]string)
	seen := make(map[int]bool)
	for i, spec := range specs {
		pattern := st.SecretScanningCustomPatterns[scope][spec.ID]
		switch {
		case pattern == nil || seen[spec.ID]:
			failures[i] = "invalid"
		case spec.Version == "" || pattern.Version != spec.Version:
			failures[i] = "custom_pattern_version_mismatch"
		case pattern.State != "unpublished":
			failures[i] = "invalid_state"
		case st.secretScanningPatternHasActiveDryRunLocked(scope, spec.ID):
			failures[i] = "dry_run_in_progress"
		default:
			patterns = append(patterns, cloneSecretScanningCustomPattern(pattern))
			results = append(results, SecretScanningDryRunResult{ID: pattern.ID, Name: pattern.Name, Version: pattern.Version, Status: "pending"})
		}
		seen[spec.ID] = true
	}
	if len(failures) != 0 {
		return 0, nil, failures
	}
	id := st.NextSecretScanningDryRunID
	st.saveSecretScanningDryRunLocked(SecretScanningDryRun{ID: id, Scope: scope, Status: "pending", RepoCount: repoCount, Patterns: results, QueuedAt: st.CurrentTime()})
	st.NextSecretScanningDryRunID++
	return id, patterns, nil
}

func (st *Store) secretScanningPatternHasActiveDryRunLocked(scope string, patternID int) bool {
	now := st.CurrentTime()
	for _, run := range st.SecretScanningDryRuns {
		if run.Scope == scope && run.active(now) &&
			slices.ContainsFunc(run.Patterns, func(p SecretScanningDryRunResult) bool { return p.ID == patternID }) {
			return true
		}
	}
	return false
}

func (st *Store) GetSecretScanningDryRun(scope string, id int) (SecretScanningDryRun, bool) {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	run, ok := st.SecretScanningDryRuns[id]
	if !ok || run.Scope != scope {
		return SecretScanningDryRun{}, false
	}
	results := make([]SecretScanningDryRunResult, 0, len(run.Patterns))
	for _, result := range run.Patterns {
		if pattern := st.SecretScanningCustomPatterns[scope][result.ID]; pattern != nil {
			result.Name = pattern.Name
			results = append(results, result)
		}
	}
	run.Patterns = results
	run.Status, run.FinishedAt = run.effectiveStatus(st.CurrentTime())
	if run.Status == "failed" {
		for i := range run.Patterns {
			run.Patterns[i].Status = run.Status
		}
	}
	return run, true
}

func (st *Store) StartSecretScanningDryRun(id int) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	run, ok := st.SecretScanningDryRuns[id]
	if !ok || run.Status != "pending" || !run.active(st.CurrentTime()) {
		return false
	}
	now := st.CurrentTime()
	run.StartedAt, run.Status = &now, "in_progress"
	run.Patterns = slices.Clone(run.Patterns)
	for i := range run.Patterns {
		run.Patterns[i].Status = run.Status
	}
	st.saveSecretScanningDryRunLocked(run)
	return true
}

func (st *Store) SecretScanningDryRunActive(id int) bool {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	run := st.SecretScanningDryRuns[id]
	return run.Status == "in_progress" && run.active(st.CurrentTime())
}

func (st *Store) FinishSecretScanningDryRun(id int, status string, counts []int, cap int) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	run := st.SecretScanningDryRuns[id]
	if run.Status != "in_progress" {
		return
	}
	st.finishSecretScanningDryRunLocked(run, status, counts, cap)
}

func (st *Store) finishSecretScanningDryRunLocked(run SecretScanningDryRun, status string, counts []int, cap int) {
	now := st.CurrentTime()
	run.FinishedAt, run.Status = &now, status
	run.Patterns = slices.Clone(run.Patterns)
	for i := range run.Patterns {
		result := &run.Patterns[i]
		result.Status = status
		if i < len(counts) {
			result.MatchCount = counts[i]
			if counts[i] == cap {
				reason := "result_cap_reached"
				result.Reason = &reason
			}
		}
	}
	st.saveSecretScanningDryRunLocked(run)
}

func (st *Store) CancelSecretScanningDryRun(scope string, id int) (found, cancelled bool) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	run, ok := st.SecretScanningDryRuns[id]
	if !ok || run.Scope != scope {
		return false, false
	}
	if !run.active(st.CurrentTime()) {
		return true, false
	}
	st.finishSecretScanningDryRunLocked(run, "cancelled", nil, 0)
	return true, true
}

func (st *Store) moveSecretScanningCustomPatternsLocked(batch *PersistBatch, oldScope, newScope string) {
	if patterns, found := st.SecretScanningCustomPatterns[oldScope]; found {
		delete(st.SecretScanningCustomPatterns, oldScope)
		st.SecretScanningCustomPatterns[newScope] = patterns
		batch.Delete("secret_scanning_custom_patterns", oldScope)
		batch.Put("secret_scanning_custom_patterns", newScope, patterns)
	}
	for id, run := range st.SecretScanningDryRuns {
		if run.Scope == oldScope {
			run.Scope = newScope
			st.SecretScanningDryRuns[id] = run
			batch.Put("secret_scanning_dry_runs", strconv.Itoa(id), secretScanningDryRunRecord{run, run.Scope, run.QueuedAt})
		}
	}
}

func (st *Store) deleteSecretScanningCustomPatternsLocked(batch *PersistBatch, scope string) {
	delete(st.SecretScanningCustomPatterns, scope)
	batch.Delete("secret_scanning_custom_patterns", scope)
	for id, run := range st.SecretScanningDryRuns {
		if run.Scope == scope {
			delete(st.SecretScanningDryRuns, id)
			batch.Delete("secret_scanning_dry_runs", strconv.Itoa(id))
		}
	}
}
