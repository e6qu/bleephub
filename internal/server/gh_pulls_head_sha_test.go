package bleephub

import (
	"net/http"
	"testing"

	"github.com/e6qu/bleephub/internal/store"
	"github.com/go-git/go-git/v5/plumbing"
)

// TestPullRequestKeepsHeadAfterBranchDeletion pins the head commit, commit list
// and files of a finished PR once its branch is gone, over REST and GraphQL.
func TestPullRequestKeepsHeadAfterBranchDeletion(t *testing.T) {
	t.Parallel()
	for name, finish := range map[string]func(*testing.T, *isolatedServer, string){
		"merge": func(t *testing.T, s *isolatedServer, pull string) {
			requireStatus(t, s.put(t, pull+"/merge", defaultToken, map[string]interface{}{"merge_method": "merge"}), http.StatusOK)
		},
		"squash": func(t *testing.T, s *isolatedServer, pull string) {
			requireStatus(t, s.put(t, pull+"/merge", defaultToken, map[string]interface{}{"merge_method": "squash"}), http.StatusOK)
		},
		"close": func(t *testing.T, s *isolatedServer, pull string) {
			requireStatus(t, s.patch(t, pull, defaultToken, map[string]interface{}{"state": "closed"}), http.StatusOK)
		},
		"planning": func(t *testing.T, s *isolatedServer, _ string) {
			repo := s.store.GetRepo("admin", "head-pin-planning")
			pr := s.store.GetPullRequestByNumber(repo.ID, 1)
			done := store.PlanningStatus{ID: 5, Name: "Done", Category: "completed"}
			updated, action, err := s.store.SetPullRequestPlanningStatus(pr.ID, pr.AuthorID, done)
			if err != nil || action != "closed" || updated.State != "CLOSED" {
				t.Fatalf("close through planning status: action %q, error %v", action, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newIsolatedServer(t)
			repo, pull, head := openHeadPinPR(t, s, "head-pin-"+name)
			finish(t, s, pull)
			requireStatus(t, s.delete(t, repo+"/git/refs/heads/feat", defaultToken), http.StatusNoContent)

			if got := restHeadSHA(t, s, pull); got != head {
				t.Errorf("REST head.sha = %q, want %q", got, head)
			}
			data := s.gqlData(t, `query($name: String!) {
				repository(owner: "admin", name: $name) { pullRequest(number: 1) { headRefOid } }
			}`, map[string]interface{}{"name": "head-pin-" + name})
			pr := data["repository"].(map[string]interface{})["pullRequest"].(map[string]interface{})
			if pr["headRefOid"] != head {
				t.Errorf("headRefOid = %v, want %q", pr["headRefOid"], head)
			}
			for _, list := range []string{"/commits", "/files"} {
				if rows := decodeJSONArray(t, s.get(t, pull+list, defaultToken)); len(rows) != 1 {
					t.Errorf("%s has %d rows, want 1", list, len(rows))
				}
			}
		})
	}
}

func TestPullRequestClosingWithMissingHeadKeepsItMissing(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	const name = "head-missing-at-close"
	_, pull, head := openHeadPinPR(t, s, name)
	stor := s.store.GetGitStorage("admin", name)
	branch := plumbing.NewBranchReferenceName("feat")
	if err := stor.RemoveReference(branch); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, s.patch(t, pull, defaultToken, map[string]interface{}{"state": "closed"}), http.StatusOK)
	if err := stor.SetReference(plumbing.NewHashReference(branch, plumbing.NewHash(head))); err != nil {
		t.Fatal(err)
	}
	if got := restHeadSHA(t, s, pull); got != "" {
		t.Fatalf("closed pull request has a head after branch recreation: %q", got)
	}
}

// TestPullRequestHeadFollowsBranchOnlyWhileOpen pins that later pushes move an
// open PR's head, leave a closed one's alone, and count again once it reopens.
func TestPullRequestHeadFollowsBranchOnlyWhileOpen(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	_, pull, head := openHeadPinPR(t, s, "head-follow")
	stor := s.store.GetGitStorage("admin", "head-follow")
	push := func(file string) string {
		t.Helper()
		hash, err := createFileCommit(stor, "feat", file, "x\n", "add "+file, repoSignature("admin", "admin@bleephub.local"))
		if err != nil {
			t.Fatalf("createFileCommit: %v", err)
		}
		return hash.String()
	}
	expect := func(when, want string) {
		t.Helper()
		if got := restHeadSHA(t, s, pull); got != want {
			t.Errorf("%s: head.sha = %q, want %q", when, got, want)
		}
	}

	expect("opened", head)
	head = push("open.txt")
	expect("pushed while open", head)
	requireStatus(t, s.patch(t, pull, defaultToken, map[string]interface{}{"state": "closed"}), http.StatusOK)
	later := push("closed.txt")
	expect("pushed while closed", head)
	requireStatus(t, s.patch(t, pull, defaultToken, map[string]interface{}{"state": "open"}), http.StatusOK)
	expect("reopened", later)
}

func openHeadPinPR(t *testing.T, s *isolatedServer, name string) (repo, pull, head string) {
	t.Helper()
	s.createTestPRRepo(t, name)
	repo = "/api/v3/repos/admin/" + name
	mustPost(t, s.post(t, repo+"/pulls", defaultToken, map[string]interface{}{
		"title": "Pin the head", "head": "feat", "base": "main",
	}))
	head = store.ResolveBranchSha(s.store.GetGitStorage("admin", name), "feat")
	return repo, repo + "/pulls/1", head
}

func restHeadSHA(t *testing.T, s *isolatedServer, pull string) string {
	t.Helper()
	pr := decodeJSONWithStatus(t, s.get(t, pull, defaultToken), http.StatusOK)
	sha, _ := pr["head"].(map[string]interface{})["sha"].(string)
	return sha
}
