package bleephub

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestPullArtifactVersionsAndWriterIdentity(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	repo := s.seedRepo(t, "pull-artifact-versions", false)
	seedPullRequestBranches(t, s.Server, repo, "feature")
	admin := s.store.LookupUserByLogin("admin")
	pr := s.store.CreatePullRequest(repo.ID, admin.ID, "Feature", "", "feature", "main", false, nil, nil, 0)
	path := fmt.Sprintf("/api/v3/repos/%s/pulls/%d/artifacts", repo.FullName, pr.Number)
	item := path + "/build-report"
	head := pullRequestHeadSHA(pr, s.store)
	otherOID := strings.Repeat("1", 40)
	expectStatus(t, s.get(t, path, ""), http.StatusNotFound, "artifacts require authentication")
	expectStatus(t, s.put(t, path+"/123", defaultToken, map[string]string{"body": "bad"}), 422, "numeric names are reserved")
	first := decodeJSONWithStatus(t, s.put(t, item, defaultToken, map[string]string{"body": "fallback"}), 201)
	if first["commit_oid"] != nil || first["number"] != float64(1) {
		t.Fatalf("created artifact = %v", first)
	}
	decodeJSONWithStatus(t, s.put(t, item, defaultToken, map[string]string{"body": "current", "commit_oid": head}), 200)
	decodeJSONWithStatus(t, s.patch(t, item, defaultToken, map[string]string{"body": "other", "commit_oid": otherOID}), 200)
	expectStatus(t, s.put(t, item, defaultToken, map[string]string{"type": "embedded_html", "body": "type change"}), 409, "type cannot change")
	for _, tc := range []struct{ query, body string }{
		{"", "current"}, {"?commit_oid=all", "other"}, {"?commit_oid=" + strings.Repeat("2", 40), "fallback"},
	} {
		got := decodeJSONArrayWithStatus(t, s.get(t, path+tc.query, defaultToken), 200)
		if len(got) != 1 || got[0]["body"] != tc.body {
			t.Fatalf("list %q = %v, want %q", tc.query, got, tc.body)
		}
	}
	expectStatus(t, s.get(t, item, defaultToken), 404, "GET requires artifact number")
	history := decodeJSONWithStatus(t, s.get(t, path+"/1?per_page=1&page=2", defaultToken), 200)
	versions := history["versions"].([]interface{})
	if len(versions) != 1 || versions[0].(map[string]interface{})["body"] != "current" || history["has_next_page"] != true {
		t.Fatalf("paginated history = %v", history)
	}
	writer, token := s.userSurfaceUser(t, "artifact-other-writer")
	if !s.store.AddRepoCollaborator("admin", repo.Name, writer.Login, "push") {
		t.Fatal("could not grant write access")
	}
	expectStatus(t, s.delete(t, item, token), 404, "name lookup is actor scoped")
	decodeJSONWithStatus(t, s.put(t, item, token, map[string]string{"body": "writer's report"}), 201)
	expectStatus(t, s.delete(t, path+"/1", token), 204, "writer can delete by number")
	if got := decodeJSONArrayWithStatus(t, s.get(t, path, defaultToken), 200); len(got) != 1 || got[0]["number"] != float64(2) {
		t.Fatalf("remaining artifacts = %v", got)
	}
}

func TestAgenticAutofixValidatesRequestsWithoutExecutor(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	repo := s.seedRepo(t, "agentic-autofix", false)
	alert := s.seedCodeScanningAlert(t, "admin", repo.Name, "test/rule", "warning", "CodeQL")
	path := "/api/v3/repos/" + repo.FullName + "/code-scanning/agentic-autofixes"
	req := func(numbers ...int) map[string][]int { return map[string][]int{"alert_numbers": numbers} }
	_, token := s.userSurfaceUser(t, "agentic-autofix-reader")
	expectStatus(t, s.post(t, path, token, req(int(alert["number"].(float64)))), 403, "reader cannot queue fixes")
	expectStatus(t, s.post(t, path, defaultToken, req()), 422, "at least one alert is required")
	expectStatus(t, s.post(t, path, defaultToken, req(99)), 404, "unknown alert")
	expectStatus(t, s.post(t, path, defaultToken, req(int(alert["number"].(float64)))), 503, "executor unavailable")
}
