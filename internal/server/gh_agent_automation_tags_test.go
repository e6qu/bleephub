package bleephub

import (
	"net/http"
	"testing"
)

func TestAgentAutomationTagVersionsAndDeletion(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	repo := s.seedRepo(t, "automation-tag-catalog", false)
	base := "/api/v3/agents/repos/" + repo.FullName
	tags := base + "/automation-tags"
	auto := base + "/automations"
	expectStatus(t, s.get(t, auto+"/configuration", defaultToken), http.StatusOK, "REST response")
	a := decodeBody(t, s.post(t, auto, defaultToken, map[string]string{
		"name": "Triage", "prompt": "Summarize issues", "type": "shared",
	}), http.StatusCreated)
	tag := decodeBody(t, s.post(t, tags, defaultToken, map[string]string{
		"name": "Support", "idempotency_key": "support-group",
	}), http.StatusCreated)
	id := tag["id"].(string)
	path := tags + "/" + id
	aPath := auto + "/" + a["id"].(string)
	version := a["tag_membership_version"].(string)

	decodeBody(t, s.put(t, aPath+"/tags/"+id, defaultToken, map[string]string{
		"expected_tag_membership_version": version,
	}), http.StatusOK)
	expectStatus(t, s.put(t, aPath+"/tags/"+id, defaultToken, map[string]string{
		"expected_tag_membership_version": version,
	}), http.StatusConflict, "REST response")
	list := decodeBody(t, s.get(t, auto+"?tag_id="+id, defaultToken), http.StatusOK)
	if list["total_count"] != float64(1) {
		t.Fatalf("tag filter returned %v", list)
	}
	updated := decodeBody(t, s.patch(t, path, defaultToken, map[string]interface{}{
		"name": "On call", "expected_tag_version": tag["version"],
	}), http.StatusOK)
	retry := decodeBody(t, s.post(t, tags, defaultToken, map[string]string{
		"name": "Different retry payload", "idempotency_key": "support-group",
	}), http.StatusCreated)
	if retry["id"] != id || retry["name"] != updated["name"] {
		t.Fatalf("create retry returned %v instead of the current tag", retry)
	}

	deletePath := path + "?expected_tag_version=" + updated["version"].(string)
	expectStatus(t, s.delete(t, deletePath, defaultToken), http.StatusNoContent, "REST response")
	expectStatus(t, s.delete(t, deletePath, defaultToken), http.StatusNoContent, "REST response")
	remaining := decodeBody(t, s.get(t, aPath+"?is_tag_membership_included=true", defaultToken), http.StatusOK)
	if ids := remaining["tag_ids"].([]interface{}); len(ids) != 0 {
		t.Fatalf("delete left attached tags: %v", ids)
	}
	expectStatus(t, s.post(t, tags, defaultToken, map[string]string{
		"name": "Support", "idempotency_key": "support-group",
	}), http.StatusConflict, "REST response")
}
