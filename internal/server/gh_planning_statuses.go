package bleephub

import (
	"github.com/e6qu/bleephub/internal/store"
	"net/http"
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
