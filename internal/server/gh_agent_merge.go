package bleephub

import (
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
	level := store.PermWrite
	if r.Method == http.MethodGet {
		level = store.PermRead
	}
	if !s.viewerHasRepoPermission(r.Context(), repo, store.ScopePullRequests, level) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	number, _ := strconv.Atoi(r.PathValue("number"))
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
		if !s.store.UpdatePullRequest(pr.ID, func(current *store.PullRequest) {
			current.AgentMerge = store.AgentMergeEnrollment{}
		}) {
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
			store.WriteGHValidationError(w, "AgentMerge", "allowed_actions", "invalid")
			return
		}
		seen[action] = true
	}
	if len(seen) == 0 {
		store.WriteGHValidationError(w, "AgentMerge", "allowed_actions", "missing_field")
		return
	}
	var next store.AgentMergeEnrollment
	status := http.StatusOK
	if !s.store.UpdatePullRequest(pr.ID, func(current *store.PullRequest) {
		if current.State != "OPEN" && current.State != "open" {
			return
		}
		next = current.AgentMerge
		now := s.store.CurrentTime()
		if next.UserID == 0 {
			status = http.StatusCreated
			next.CreatedAt = now
		}
		next.UpdatedAt = now
		next.Actions = slices.Clone(req.Actions)
		next.UserID = viewerID
		current.AgentMerge = next
	}) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	if next.UserID == 0 {
		writeGHError(w, http.StatusConflict, "The pull request is closed")
		return
	}
	writeJSON(w, status, agentMergeJSON(next))
}

func agentMergeJSON(value store.AgentMergeEnrollment) map[string]interface{} {
	return map[string]interface{}{
		"allowed_actions": value.Actions, "user": map[string]int{"id": value.UserID},
		"created_at": value.CreatedAt.Format(time.RFC3339), "updated_at": value.UpdatedAt.Format(time.RFC3339),
	}
}
