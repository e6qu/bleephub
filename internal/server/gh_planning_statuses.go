package bleephub

import (
	"net/http"
	"strings"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) handleListPlanningStatuses(w http.ResponseWriter, r *http.Request) {
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return
	}
	if !repo.HasIssues || !s.viewerHasRepoPermission(r.Context(), repo, store.ScopeIssues, store.PermRead) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, store.PlanningStatuses[:])
}

func planningStatusByName(name string) *store.PlanningStatus {
	for _, status := range store.PlanningStatuses {
		if strings.EqualFold(status.Name, name) {
			return &status
		}
	}
	return nil
}

func issuePlanningStatus(issue *store.Issue) *store.PlanningStatus {
	if issue.State == "CLOSED" {
		switch issue.StateReason {
		case "NOT_PLANNED":
			return planningStatusByName("Not planned")
		case "DUPLICATE":
			return planningStatusByName("Duplicate")
		default:
			return planningStatusByName("Done")
		}
	}
	for _, status := range store.PlanningStatuses {
		if status.ID == issue.PlanningStatusID {
			return &status
		}
	}
	return planningStatusByName("Backlog")
}

func (s *Server) resolveIssuePlanningUpdate(w http.ResponseWriter, r *http.Request, repo *store.Repo, issue *store.Issue, req map[string]interface{}) (*store.PlanningStatus, int, bool) {
	var status *store.PlanningStatus
	state, _ := req["state"].(string)
	reason, _ := req["state_reason"].(string)
	if value, present := req["status"]; present && repo.HasIssues {
		if !s.viewerHasRepoPermission(r.Context(), repo, store.ScopeIssues, store.PermWrite) {
			writeGHError(w, http.StatusForbidden, "Resource not accessible")
			return nil, 0, false
		}
		name, _ := value.(string)
		status = planningStatusByName(name)
		if status == nil {
			store.WriteGHValidationError(w, "Issue", "status", "invalid")
			return nil, 0, false
		}
		expectedState, expectedReason := status.IssueState()
		if (state != "" && state != expectedState) ||
			(reason != "" && reason != expectedReason && !(expectedState == "open" && reason == "reopened")) {
			store.WriteGHValidationError(w, "Issue", "status", "invalid")
			return nil, 0, false
		}
		req["state"] = expectedState
		if expectedReason != "" {
			req["state_reason"] = expectedReason
		}
		state, reason = expectedState, expectedReason
	}
	if reason != "duplicate" {
		return status, 0, true
	}
	if state != "closed" {
		store.WriteGHValidationError(w, "Issue", "state_reason", "invalid")
		return nil, 0, false
	}
	id, _ := req["duplicate_issue_id"].(float64)
	if id <= 0 || id == float64(issue.ID) || id != float64(int(id)) {
		store.WriteGHValidationError(w, "Issue", "duplicate_issue_id", "invalid")
		return nil, 0, false
	}
	canonical := s.store.GetIssue(int(id))
	if canonical == nil || !s.viewerHasRepoPermission(r.Context(), s.store.GetRepoByID(canonical.RepoID), store.ScopeIssues, store.PermRead) {
		store.WriteGHValidationError(w, "Issue", "duplicate_issue_id", "invalid")
		return nil, 0, false
	}
	return status, canonical.ID, true
}
