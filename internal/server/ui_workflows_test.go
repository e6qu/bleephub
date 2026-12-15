package bleephub

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/e6qu/bleephub/internal/store"
)

func TestUIWorkflowRunsReturnNewestReadableSummaries(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	outsider, outsiderToken := s.newUser(t, "workflow-outsider")
	first := s.store.CreateRepo(admin, "first", "", false)
	second := s.store.CreateRepo(admin, "second", "", true)
	hidden := s.store.CreateRepo(outsider, "other-private", "", true)
	when := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	s.store.Mu.Lock()
	for _, wf := range []*store.Workflow{
		{RunID: 1, RepoFullName: first.FullName, CreatedAt: when},
		{RunID: 2, RepoFullName: first.FullName, CreatedAt: when.Add(time.Second)},
		{RunID: 3, RepoFullName: second.FullName, CreatedAt: when.Add(time.Second),
			Name: "CI", Status: store.WorkflowStatusCompleted, Result: "failure", EventName: "push",
			Jobs: map[string]*store.WorkflowJob{"build-1": {}, "build-2": {}}},
		{RunID: 4, RepoFullName: hidden.FullName, CreatedAt: when.Add(time.Minute)},
		{RunID: 5, CreatedAt: when.Add(time.Minute)}, // Operator run, no repository detail route.
	} {
		wf.ID = strconv.Itoa(wf.RunID)
		s.store.Workflows[wf.ID] = wf
		s.store.SyncWorkflowIndexesLocked(wf)
	}
	s.store.Mu.Unlock()

	const route = "/ui-data/workflow-runs"
	for _, tc := range []struct {
		token string
		want  []int
	}{
		{defaultToken, []int{3, 2}},
		{outsiderToken, []int{4}},
	} {
		resp := pagedJSONRequest(t, s.Server, http.MethodGet, route+"?limit=2", tc.token, nil)
		var got []uiWorkflowRun
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &got) != nil {
			t.Fatalf("workflow summaries status %d, body %s", resp.Code, resp.Body)
		}
		var ids []int
		for _, run := range got {
			ids = append(ids, run.RunID)
		}
		if !slices.Equal(ids, tc.want) {
			t.Fatalf("workflow run IDs = %v, want %v", ids, tc.want)
		}
		if got[0].RunID == 3 {
			want := uiWorkflowRun{
				RunID: 3, Name: "CI", RepoFullName: second.FullName, CreatedAt: "2026-01-01T12:00:01Z",
				EventName: "push", Status: "completed", Result: "failure", JobCount: 2,
			}
			if got[0] != want {
				t.Fatalf("workflow summary = %#v, want %#v", got[0], want)
			}
		}
	}

	for _, tc := range []struct {
		query string
		token string
		want  int
	}{
		{"", "", http.StatusUnauthorized},
		{"?limit=0", defaultToken, http.StatusUnprocessableEntity},
		{"?limit=101", defaultToken, http.StatusUnprocessableEntity},
	} {
		resp := pagedJSONRequest(t, s.Server, http.MethodGet, route+tc.query, tc.token, nil)
		if resp.Code != tc.want {
			t.Fatalf("workflow summaries for %q status %d, want %d", tc.query, resp.Code, tc.want)
		}
	}
}

func TestUIListCommitsRequiresPrivateRepositoryAccess(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "private-commits", "", true)
	_, token := s.newUser(t, "commit-outsider")
	path := "/ui-data/repos/" + repo.FullName + "/commits"
	for _, tc := range []struct {
		token string
		want  int
	}{
		{token, http.StatusNotFound},
		{defaultToken, http.StatusOK},
	} {
		resp := pagedJSONRequest(t, s.Server, http.MethodGet, path, tc.token, nil)
		if resp.Code != tc.want {
			t.Fatalf("private commit list status %d, want %d (body %s)", resp.Code, tc.want, resp.Body)
		}
	}
}
