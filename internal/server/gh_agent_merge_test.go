package bleephub

import (
	"fmt"
	"net/http"
	"testing"
)

func TestAgentMergeEnrollmentRequiresWriterAndProtectsEnroller(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	repo := s.seedRepo(t, "agent-merge-enrollment", false)
	seedPullRequestBranches(t, s.Server, repo, "feature")
	admin := s.store.LookupUserByLogin("admin")
	pull := s.store.CreatePullRequest(repo.ID, admin.ID, "Feature", "", "feature", "main", false, nil, nil, 0)
	if pull == nil {
		t.Fatal("could not create fixture pull request")
	}
	writer, writerToken := s.userSurfaceUser(t, "agent-merge-writer")
	_, readerToken := s.userSurfaceUser(t, "agent-merge-reader")
	if !s.store.AddRepoCollaborator("admin", repo.Name, writer.Login, "push") {
		t.Fatal("could not grant write access")
	}
	path := fmt.Sprintf("/api/v3/agents/repos/%s/pulls/%d/agent-merge", repo.FullName, pull.Number)
	request := map[string][]string{"allowed_actions": {"fix_ci"}}
	expectStatus(t, s.put(t, path, defaultToken, request), http.StatusCreated, "enroll")
	expectStatus(t, s.get(t, path, readerToken), http.StatusForbidden, "read as reader")
	expectStatus(t, s.get(t, path, writerToken), http.StatusOK, "read as writer")
	expectStatus(t, s.put(t, path, writerToken, request), http.StatusForbidden, "change another user's enrollment")
	expectStatus(t, s.delete(t, path, writerToken), http.StatusNoContent, "disable as writer")
	expectStatus(t, s.get(t, path, defaultToken), http.StatusNotFound, "read after disabling")
}
