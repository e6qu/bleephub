package bleephub

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) registerAgentMergeRoutes() {
	const enrollment = "/api/v3/agents/repos/{owner}/{repo}/pulls/{number}/agent-merge"
	s.route("GET "+enrollment, s.handleAgentMerge)
	s.route("PUT "+enrollment, s.handleAgentMerge)
	s.route("DELETE "+enrollment, s.handleAgentMerge)
}

func (s *Server) handleAgentMerge(w http.ResponseWriter, r *http.Request) {
	viewer := s.automationViewer(w, r)
	if viewer == nil {
		return
	}
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return
	}
	if !s.viewerHasRepoPermission(r.Context(), repo, store.ScopeAgentTasks, store.PermWrite) ||
		!agentRepoClassicScopeAllowed(r, repo) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number <= 0 {
		writeAgentValidationError(w, "invalid", "A valid pull request number is required")
		return
	}
	pr := s.store.GetPullRequestByNumber(repo.ID, number)
	if pr == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if pr.AgentMerge.UserID == 0 {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		writeJSON(w, http.StatusOK, agentMergeJSON(pr.AgentMerge))
	case http.MethodPut:
		s.handlePutAgentMerge(w, r, pr, viewer.ID)
	case http.MethodDelete:
		if _, _, err := s.store.SetAgentMergeEnrollment(pr.ID, viewer.ID, nil); err != nil {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handlePutAgentMerge(w http.ResponseWriter, r *http.Request, pr *store.PullRequest, viewerID int) {
	var req struct {
		Actions []string `json:"allowed_actions"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	seen := map[string]bool{}
	for _, action := range req.Actions {
		if !slices.Contains([]string{"fix_ci", "resolve_merge_conflicts"}, action) || seen[action] {
			writeAgentValidationError(w, "invalid", "Invalid or duplicate allowed action")
			return
		}
		seen[action] = true
	}
	if len(seen) == 0 {
		writeAgentValidationError(w, "missing_field", "At least one allowed action is required")
		return
	}
	next, created, err := s.store.SetAgentMergeEnrollment(pr.ID, viewerID, req.Actions)
	switch {
	case errors.Is(err, store.ErrAgentMergePullNotFound):
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	case errors.Is(err, store.ErrAgentMergeUnavailable):
		writeGHError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, store.ErrAgentMergeWrongUser), errors.Is(err, store.ErrAgentMergeNotLicensed):
		writeGHError(w, http.StatusForbidden, err.Error())
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, agentMergeJSON(next))
}

func agentMergeJSON(value store.AgentMergeEnrollment) map[string]interface{} {
	return map[string]interface{}{
		"allowed_actions": value.Actions, "user": map[string]int{"id": value.UserID},
		"created_at": value.CreatedAt.Format(time.RFC3339), "updated_at": value.UpdatedAt.Format(time.RFC3339),
	}
}
