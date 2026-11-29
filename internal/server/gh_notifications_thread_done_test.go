package bleephub

import (
	"strconv"
	"testing"
)

// TestNotificationThreadMarkDone exercises DELETE
// /notifications/threads/{thread_id} ("mark a thread as done"): the thread
// disappears from the user's notification list.
func TestNotificationThreadMarkDone(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	repoKey := s.createTestRepo(t)
	resp := s.post(t, repoKey.path()+"/issues", defaultToken, map[string]interface{}{
		"title": "thread-done source issue",
	})
	issue := decodeJSONWithStatus(t, resp, 201)
	threadID := "issue-" + strconv.Itoa(int(issue["id"].(float64)))
	thread := decodeJSONWithStatus(t, s.get(t, "/api/v3/notifications/threads/"+threadID, defaultToken), 200)
	subject, _ := thread["subject"].(map[string]interface{})
	if subject == nil || subject["title"] != "thread-done source issue" {
		t.Fatalf("notification thread %s subject = %v", threadID, subject)
	}

	del := s.delete(t, "/api/v3/notifications/threads/"+threadID, defaultToken)
	del.Body.Close()
	if del.StatusCode != 204 {
		t.Fatalf("mark-done status = %d, want 204", del.StatusCode)
	}

	for query, want := range map[string]bool{
		"":                        false,
		"?is_done=true":           false,
		"?all=true&is_done=false": false,
		"?all=true&is_done=true":  true,
		"?all=true":               true,
	} {
		threads := decodeJSONArray(t, s.get(t, "/api/v3/notifications"+query, defaultToken))
		found := false
		for _, thread := range threads {
			found = found || thread["id"] == threadID
		}
		if found != want {
			t.Fatalf("with %q, found dismissed thread = %t, wanted %t", query, found, want)
		}
	}

	// Unknown thread → 404; unauthenticated → 401.
	del = s.delete(t, "/api/v3/notifications/threads/999999999", defaultToken)
	del.Body.Close()
	if del.StatusCode != 404 {
		t.Fatalf("unknown thread status = %d, want 404", del.StatusCode)
	}
	del = s.delete(t, "/api/v3/notifications/threads/"+threadID, "")
	del.Body.Close()
	if del.StatusCode != 401 {
		t.Fatalf("unauthenticated status = %d, want 401", del.StatusCode)
	}
}
