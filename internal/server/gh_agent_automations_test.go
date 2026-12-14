package bleephub

import (
	"net/http"
	"testing"
)

func TestAgentAutomationRevisionAndManualRun(t *testing.T) {
	t.Parallel()
	srv := newIsolatedServer(t)
	repo := srv.createTestRepo(t)
	path := "/api/v3/agents/repos/" + repo.fullName() + "/automations"
	_, otherToken := srv.userSurfaceUser(t, "automation-outsider")
	resp := srv.post(t, path, defaultToken, map[string]interface{}{
		"name": "Triage", "prompt": "Summarize the issue",
		"triggers": map[string]interface{}{"issue_opened": map[string]string{"query": "is:open"}},
	})
	created := decodeJSON(t, resp)
	id, ok := created["id"].(string)
	if resp.StatusCode != http.StatusCreated || !ok {
		t.Fatalf("create returned %d with %v", resp.StatusCode, created)
	}
	resource := path + "/" + id
	resp = srv.get(t, resource, otherToken)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("another user read a personal automation: %d", resp.StatusCode)
	}
	expectStatus(t, srv.patch(t, resource, defaultToken, map[string]interface{}{"enabled": nil}), http.StatusUnprocessableEntity, "reject explicit null")
	resp = srv.patch(t, resource, defaultToken, map[string]string{"prompt": "Summarize the updated issue"})
	if got := decodeJSON(t, resp); resp.StatusCode != http.StatusOK || got["prompt"] != "Summarize the updated issue" {
		t.Fatalf("edit returned %d with %v", resp.StatusCode, got)
	}
	revisions := decodeJSON(t, srv.get(t, resource+"/revisions", defaultToken))["revisions"]
	if got := revisions.([]interface{}); len(got) != 2 {
		t.Fatalf("revision history = %v", got)
	}
	resp = srv.post(t, resource+"/tasks", defaultToken, map[string]string{"event": "manual", "context": "Use the latest comments"})
	run := decodeJSON(t, resp)
	taskID, ok := run["task_id"].(string)
	if resp.StatusCode != http.StatusAccepted || !ok {
		t.Fatalf("manual run returned %d with %v", resp.StatusCode, run)
	}
	tasks := decodeJSON(t, srv.get(t, resource+"/tasks", defaultToken))["tasks"].([]interface{})
	if len(tasks) != 1 || tasks[0].(map[string]interface{})["id"] != taskID {
		t.Fatalf("tasks = %v", tasks)
	}
	resp = srv.get(t, "/api/v3/agents/tasks/"+taskID, otherToken)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("another user read a personal automation task: %d", resp.StatusCode)
	}
	resp = srv.delete(t, resource, defaultToken)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete returned %d", resp.StatusCode)
	}
}
