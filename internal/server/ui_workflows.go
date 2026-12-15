package bleephub

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/e6qu/bleephub/internal/store"
)

type uiWorkflowRun struct {
	RunID        int    `json:"runId"`
	Name         string `json:"name"`
	RepoFullName string `json:"repoFullName"`
	CreatedAt    string `json:"createdAt"`
	EventName    string `json:"eventName"`
	Status       string `json:"status"`
	Result       string `json:"result"`
	JobCount     int    `json:"jobCount"`
}

func compareRecentWorkflows(a, b *store.Workflow) int {
	return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.RunID, a.RunID))
}

func (s *Server) handleUIListWorkflowRuns(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := ghUserFromContext(ctx)
	if user == nil {
		writeGHError(w, http.StatusUnauthorized, "Requires authentication")
		return
	}

	limit := 30
	if values, ok := r.URL.Query()["limit"]; ok {
		requested, err := strconv.Atoi(values[0])
		if err != nil || requested < 1 || requested > 100 {
			writeGHError(w, http.StatusUnprocessableEntity, "limit must be between 1 and 100")
			return
		}
		limit = requested
	}

	repos := s.store.ListReposForAuthUser(user, store.RepoListOptions{NoPaginate: true})
	readable := repos[:0]
	for _, repo := range repos {
		if s.viewerHasRepoPermission(ctx, repo, store.ScopeActions, store.PermRead) {
			readable = append(readable, repo)
		}
	}

	// Keep only the newest limit runs as the repository indexes are scanned.
	// Run state and job counts are copied while holding the same read lock.
	recent := make([]*store.Workflow, 0, limit)
	s.store.Mu.RLock()
	for _, repo := range readable {
		if current := s.store.ReposByName[repo.FullName]; current == nil || current.ID != repo.ID {
			continue
		}
		for wf := range s.store.RepositoryWorkflowsLocked(repo.FullName) {
			if len(recent) == limit && compareRecentWorkflows(wf, recent[limit-1]) >= 0 {
				continue
			}
			if len(recent) == limit {
				recent = recent[:limit-1]
			}
			index, _ := slices.BinarySearchFunc(recent, wf, compareRecentWorkflows)
			recent = slices.Insert(recent, index, wf)
		}
	}
	runs := make([]uiWorkflowRun, 0, len(recent))
	for _, wf := range recent {
		status := runStatus(wf)
		result, _ := runConclusion(status, string(wf.Result)).(string)
		runs = append(runs, uiWorkflowRun{
			RunID: wf.RunID, Name: wf.Name, RepoFullName: wf.RepoFullName,
			CreatedAt: wf.CreatedAt.UTC().Format(time.RFC3339), EventName: eventOf(wf),
			Status: status, Result: result, JobCount: len(wf.Jobs),
		})
	}
	s.store.Mu.RUnlock()

	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, runs)
}
