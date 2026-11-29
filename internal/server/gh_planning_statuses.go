package bleephub

import (
	"net/http"
	"strings"

	"github.com/e6qu/bleephub/internal/store"
)

// GitHub defines stable status IDs and a fixed display order shared by all
// repositories that accept issues.
type planningStatus struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
}

var issuePlanningStatuses = [...]planningStatus{
	{ID: 2, Name: "Backlog", Category: "backlog"},
	{ID: 3, Name: "Todo", Category: "planned"},
	{ID: 4, Name: "In progress", Category: "started"},
	{ID: 8, Name: "In review", Category: "started"},
	{ID: 5, Name: "Done", Category: "completed"},
	{ID: 6, Name: "Not planned", Category: "not_planned"},
	{ID: 7, Name: "Duplicate", Category: "duplicate"},
}

func (s *Server) handleListPlanningStatuses(w http.ResponseWriter, r *http.Request) {
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return
	}
	if !repo.HasIssues || !s.viewerHasRepoPermission(r.Context(), repo, store.ScopeIssues, store.PermRead) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, issuePlanningStatuses[:])
}

func planningStatusByName(name string) *planningStatus {
	for _, status := range issuePlanningStatuses {
		if strings.EqualFold(status.Name, name) {
			return &status
		}
	}
	return nil
}

func (status *planningStatus) issueState() (state, reason string) {
	switch status.Category {
	case "completed":
		return "closed", "completed"
	case "not_planned":
		return "closed", "not_planned"
	case "duplicate":
		return "closed", "duplicate"
	default:
		return "open", ""
	}
}

func issuePlanningStatus(issue *store.Issue) *planningStatus {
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
	for _, status := range issuePlanningStatuses {
		if status.ID == issue.PlanningStatusID {
			return &status
		}
	}
	return planningStatusByName("Backlog")
}

func (s *Server) resolveIssuePlanningUpdate(w http.ResponseWriter, r *http.Request, repo *store.Repo, issue *store.Issue, req map[string]interface{}) (*planningStatus, int, bool) {
	var status *planningStatus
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
		expectedState, expectedReason := status.issueState()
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
