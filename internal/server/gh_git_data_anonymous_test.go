package bleephub

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/e6qu/bleephub/internal/store"
	gitStorage "github.com/go-git/go-git/v5/storage"
)

// TestGitDataReadsAnonymously pins that the Git data reads of a public
// repository need no credential, while a private or missing repository is the
// same 404 and a bad credential is still refused.
func TestGitDataReadsAnonymously(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	public, private := "/api/v3/repos/admin/anon-public", "/api/v3/repos/admin/anon-private"
	for name, hidden := range map[string]bool{"anon-public": false, "anon-private": true} {
		mustPost(t, s.post(t, "/api/v3/user/repos", defaultToken, map[string]interface{}{
			"name": name, "auto_init": true, "private": hidden,
		}))
	}

	for _, repo := range []string{public, private} {
		for _, path := range gitDataReadPaths(t, s, repo) {
			want := http.StatusOK
			if repo == private {
				want = http.StatusNotFound
			}
			requireStatus(t, s.get(t, repo+path, defaultToken), http.StatusOK)
			requireStatus(t, s.get(t, repo+path, ""), want)
			requireStatus(t, s.get(t, repo+path, "not-a-token"), http.StatusUnauthorized)
		}
	}
	requireStatus(t, s.get(t, "/api/v3/repos/admin/anon-missing/git/ref/heads/main", ""), http.StatusNotFound)

	ref := public + "/git/ref/heads/main"
	resp := s.get(t, ref, "")
	requireStatus(t, resp, http.StatusOK)
	if got := resp.Header.Get("X-RateLimit-Limit"); got != "60" {
		t.Errorf("anonymous rate limit = %q, want 60", got)
	}
	request := httptest.NewRequest(http.MethodGet, ref, nil)
	request.SetBasicAuth("anonymous", "")
	request.SetPathValue("owner", "admin")
	request.SetPathValue("repo", "anon-public")
	recorder := httptest.NewRecorder()
	s.requireGitDataRead(s.handleGetRefs)(recorder, request)
	requireStatus(t, recorder.Result(), http.StatusUnauthorized)

	// Writes and the other contents:read routes stay closed to anonymous callers.
	requireStatus(t, s.post(t, public+"/git/blobs", "", map[string]interface{}{"content": "x"}), http.StatusUnauthorized)
	requireStatus(t, s.get(t, public+"/code-scanning/codeql/databases", ""), http.StatusUnauthorized)
}

func TestGitDataReadRejectsStaleTarget(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	const name = "anon-visibility-change"
	mustPost(t, s.post(t, "/api/v3/user/repos", defaultToken, map[string]interface{}{
		"name": name, "auto_init": true,
	}))
	request := httptest.NewRequest(http.MethodGet, "/api/v3/repos/admin/"+name+"/git/ref/heads/main", nil)
	request.SetPathValue("owner", "admin")
	request.SetPathValue("repo", name)
	recorder := httptest.NewRecorder()
	read := s.requireGitDataRead(func(w http.ResponseWriter, r *http.Request, _ *store.Repo, _ gitStorage.Storer) {
		if !s.store.UpdateRepo("admin", name, func(repo *store.Repo) { repo.Private = true }) {
			t.Fatal("could not change repository visibility")
		}
		s.writeGitDataJSON(w, r, map[string]string{"ref": "refs/heads/main"})
	})
	read(recorder, request)
	requireStatus(t, recorder.Result(), http.StatusNotFound)
}

// gitDataReadPaths names one readable object of each kind, tagging main first.
func gitDataReadPaths(t *testing.T, s *isolatedServer, repo string) []string {
	t.Helper()
	sha := func(obj interface{}) string { return obj.(map[string]interface{})["sha"].(string) }
	ref := decodeJSONWithStatus(t, s.get(t, repo+"/git/ref/heads/main", defaultToken), http.StatusOK)
	commit := sha(ref["object"])
	tree := sha(decodeJSONWithStatus(t, s.get(t, repo+"/git/commits/"+commit, defaultToken), http.StatusOK)["tree"])
	entries := decodeJSONWithStatus(t, s.get(t, repo+"/git/trees/"+tree, defaultToken), http.StatusOK)["tree"].([]interface{})
	tag := sha(decodeJSONWithStatus(t, s.post(t, repo+"/git/tags", defaultToken, map[string]interface{}{
		"tag": "v1", "message": "v1", "object": commit, "type": "commit",
	}), http.StatusCreated))
	return []string{
		"/git/ref/heads/main", "/git/refs/heads/main", "/git/matching-refs/heads",
		"/git/commits/" + commit, "/git/trees/" + tree, "/git/blobs/" + sha(entries[0]), "/git/tags/" + tag,
	}
}
