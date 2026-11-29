package bleephub

import (
	"fmt"
	"net/http"
	"testing"
)

func TestIssuePlanningStatusTransitions(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	repo := s.createTestRepo(t)
	issues := repo.path() + "/issues"
	check := func(got map[string]interface{}, name, state string) {
		t.Helper()
		status, ok := got["status"].(map[string]interface{})
		if !ok || status["name"] != name || got["state"] != state {
			t.Fatalf("wanted %s/%s, got %v", name, state, got)
		}
	}
	catalog := decodeJSONArray(t, s.get(t, repo.path()+"/planning-statuses", defaultToken))
	if len(catalog) != 7 {
		t.Fatalf("status catalog = %v", catalog)
	}
	canonical := decodeJSON(t, s.post(t, issues, defaultToken, map[string]string{"title": "Canonical"}))
	check(canonical, "Backlog", "open")
	item := decodeJSON(t, s.post(t, issues, defaultToken, map[string]string{"title": "Tracked", "status": "In progress"}))
	check(item, "In progress", "open")
	url := fmt.Sprintf("%s/%.0f", issues, item["number"])
	resp := s.patch(t, url, defaultToken, map[string]string{"title": "Do not store", "status": "Done", "state": "open"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("inconsistent status returned %d", resp.StatusCode)
	}
	got := decodeJSON(t, s.get(t, url, defaultToken))
	check(got, "In progress", "open")
	if got["title"] != "Tracked" {
		t.Fatalf("failed edit changed title: %v", got)
	}
	got = decodeJSON(t, s.patch(t, url, defaultToken, map[string]interface{}{"status": "Duplicate", "duplicate_issue_id": canonical["id"]}))
	check(got, "Duplicate", "closed")
	if got["state_reason"] != "duplicate" {
		t.Fatalf("duplicate state reason = %v", got["state_reason"])
	}
	got = decodeJSON(t, s.patch(t, url, defaultToken, map[string]string{"status": "Todo"}))
	check(got, "Todo", "open")
	got = decodeJSON(t, s.patch(t, url, defaultToken, map[string]string{"state": "closed", "state_reason": "not_planned"}))
	check(got, "Not planned", "closed")
}
