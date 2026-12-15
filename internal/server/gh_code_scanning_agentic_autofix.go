package bleephub

import (
	"encoding/json"
	"net/http"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) handleQueueAgenticAutofix(w http.ResponseWriter, r *http.Request) {
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return
	}
	ctx := r.Context()
	if repo.Archived || ghUserFromContext(ctx) == nil || !agentRepoClassicScopeAllowed(r, repo) ||
		!s.viewerHasRepoPermission(ctx, repo, store.ScopeContents, store.PermWrite) ||
		!s.viewerHasRepoPermission(ctx, repo, store.ScopeSecurityEvents, store.PermWrite) {
		writeGHError(w, http.StatusForbidden, "Must have write access to contents and code scanning alerts")
		return
	}
	var input map[string]json.RawMessage
	if !decodeJSONBody(w, r, &input) {
		return
	}
	var numbers []int
	if len(input) != 1 || json.Unmarshal(input["alert_numbers"], &numbers) != nil || len(numbers) < 1 || len(numbers) > 25 {
		store.WriteGHValidationError(w, "CodeScanningAgenticAutofix", "alert_numbers", "invalid")
		return
	}
	for _, number := range numbers {
		if number < 1 {
			store.WriteGHValidationError(w, "CodeScanningAgenticAutofix", "alert_numbers", "invalid")
			return
		}
	}
	for _, number := range numbers {
		alert := s.store.GetCodeScanningAlert(repo.FullName, number)
		if alert == nil {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		if alert.State != "open" {
			store.WriteGHValidationError(w, "CodeScanningAgenticAutofix", "alert_numbers", "invalid")
			return
		}
	}
	writeGHError(w, http.StatusServiceUnavailable, "The agentic autofix service is unavailable")
}
