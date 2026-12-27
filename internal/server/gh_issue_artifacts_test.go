package bleephub

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIssueArtifactLifecycleAndVersions(t *testing.T) {
	t.Parallel()
	srv := newIsolatedServer(t)
	repo := srv.createTestRepo(t)
	issue := decodeJSON(t, srv.post(t, repo.path()+"/issues", defaultToken, map[string]string{"title": "Track the experiment"}))
	artifacts := fmt.Sprintf("%s/issues/%.0f/artifacts", repo.path(), issue["number"])
	resp := srv.post(t, artifacts, defaultToken, map[string]string{
		"type": "embedded_html", "name": "Prototype", "body": "<h1>Prototype</h1><script>alert(1)</script>",
	})
	created := decodeJSON(t, resp)
	if resp.StatusCode != http.StatusCreated || created["number"] != float64(1) {
		t.Fatalf("create returned %d with %v", resp.StatusCode, created)
	}
	html, _ := created["body_html"].(string)
	if !strings.Contains(html, "<h1>Prototype</h1>") || strings.Contains(html, "<script>") {
		t.Fatalf("unsafe or missing rendered body: %q", html)
	}
	item := artifacts + "/1"
	resp = srv.patch(t, item, defaultToken, map[string]string{"name": "Revised prototype"})
	if got := decodeJSON(t, resp); resp.StatusCode != http.StatusOK || got["name"] != "Revised prototype" {
		t.Fatalf("patch returned %d with %v", resp.StatusCode, got)
	}
	resp = srv.get(t, item+"?per_page=1", "")
	history := decodeJSON(t, resp)
	if resp.StatusCode != http.StatusOK || history["total_count"] != float64(2) || history["has_next_page"] != true {
		t.Fatalf("version history returned %d with %v", resp.StatusCode, history)
	}
	negativePage := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s?per_page=1&page=%d", item, math.MinInt), nil)
	if start, end := issueArtifactPage(negativePage, 2); start != 0 || end != 1 {
		t.Fatalf("version history for a negative page spans %d:%d, want 0:1", start, end)
	}
	if got := decodeJSONArray(t, srv.get(t, artifacts+"?type=plan", "")); len(got) != 0 {
		t.Fatalf("type filter returned %v", got)
	}
	resp = srv.delete(t, item, defaultToken)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete returned %d", resp.StatusCode)
	}
	resp = srv.post(t, artifacts, defaultToken, map[string]string{"name": "Next artifact", "body": "More context"})
	if got := decodeJSON(t, resp); resp.StatusCode != http.StatusCreated || got["number"] != float64(2) {
		t.Fatalf("creation after deletion returned %d with %v", resp.StatusCode, got)
	}
}
