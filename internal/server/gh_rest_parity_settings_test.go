package bleephub

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/e6qu/bleephub/internal/store"
)

func TestDependabotRunnerSettingsLifecycle(t *testing.T) {
	t.Parallel()
	srv := newIsolatedServer(t)
	repo := srv.createTestRepo(t)
	path := repo.path() + "/dependabot/runner-settings"
	standard := map[string]interface{}{"runner_type": "standard"}
	labeled := map[string]interface{}{
		"runner_type": "labeled", "runner_labels": []string{"dependabot"}, "runner_group": "secure",
	}
	if got := decodeJSON(t, srv.get(t, path, defaultToken)); got["runner_type"] != "standard" {
		t.Fatalf("default settings = %v", got)
	}
	resp := srv.put(t, path, defaultToken, labeled)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("set labeled on public repo = %d", resp.StatusCode)
	}
	srv.store.UpdateRepo(repo.owner, repo.name, func(repo *store.Repo) {
		repo.Private = true
		repo.Visibility = "private"
	})
	if got := decodeJSON(t, srv.put(t, path, defaultToken, labeled)); got["runner_group"] != "secure" {
		t.Fatalf("updated settings = %v", got)
	}
	if got := decodeJSON(t, srv.get(t, path, defaultToken)); got["runner_type"] != "labeled" {
		t.Fatalf("stored settings = %v", got)
	}
	if got := decodeJSON(t, srv.put(t, path, defaultToken, standard)); got["runner_group"] != nil {
		t.Fatalf("cleared settings = %v", got)
	}
}

func TestRepositoryPlanningStatusesFollowIssueAvailability(t *testing.T) {
	t.Parallel()
	srv := newIsolatedServer(t)
	repo := srv.createTestRepo(t)
	path := repo.path() + "/planning-statuses"
	got := decodeJSONArray(t, srv.get(t, path, defaultToken))
	if len(got) != 7 || got[0]["name"] != "Backlog" || got[3]["name"] != "In review" || got[6]["name"] != "Duplicate" {
		t.Fatalf("planning statuses = %v", got)
	}
	srv.store.UpdateRepo(repo.owner, repo.name, func(repo *store.Repo) {
		repo.HasIssues = false
	})
	resp := srv.get(t, path, defaultToken)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled issue tracker returned %d", resp.StatusCode)
	}
}

func TestAdvisoryCommentsRespectEmbargo(t *testing.T) {
	t.Parallel()
	srv := newIsolatedServer(t)
	repo := srv.createTestRepo(t)
	_, readerToken := srv.userSurfaceUser(t, "advisory-reader")
	resp := srv.post(t, repo.path()+"/security-advisories", defaultToken, map[string]interface{}{
		"summary": "Dependency advisory", "description": "Repository-owned advisory", "severity": "high",
	})
	advisory := decodeJSON(t, resp)
	id, ok := advisory["ghsa_id"].(string)
	if !ok {
		t.Fatalf("advisory create returned %d with %v", resp.StatusCode, advisory)
	}
	path := repo.path() + "/security-advisories/" + id + "/comments"
	resp = srv.post(t, path, defaultToken, map[string]string{"body": "Internal discussion"})
	comment := decodeJSON(t, resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("comment create returned %d with %v", resp.StatusCode, comment)
	}
	commentPath := fmt.Sprintf("%s/%.0f", path, comment["id"])
	if got := decodeJSONArray(t, srv.get(t, path, readerToken)); len(got) != 0 {
		t.Fatalf("draft comments visible to reader: %v", got)
	}
	saved := srv.store.GetSecurityAdvisoryByGHSA(srv.store.GetRepo(repo.owner, repo.name).ID, id)
	now := srv.store.CurrentTime()
	srv.store.UpdateSecurityAdvisory(saved.ID, func(advisory *store.SecurityAdvisory) {
		advisory.State = "published"
		advisory.PublishedAt = &now
	})
	resp = srv.get(t, commentPath, readerToken)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("internal comment visible after publication: %d", resp.StatusCode)
	}
	resp = srv.patch(t, commentPath, defaultToken, map[string]string{"body": "Corrected internal discussion"})
	if got := decodeJSON(t, resp); resp.StatusCode != http.StatusOK || got["body"] != "Corrected internal discussion" {
		t.Fatalf("comment patch returned %d with %v", resp.StatusCode, got)
	}
	resp = srv.post(t, path, defaultToken, map[string]string{"body": "Published discussion"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("public comment create returned %d", resp.StatusCode)
	}
	if got := decodeJSONArray(t, srv.get(t, path, readerToken)); len(got) != 1 || got[0]["body"] != "Published discussion" {
		t.Fatalf("eligible comments = %v", got)
	}
}
