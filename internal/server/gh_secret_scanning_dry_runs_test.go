package bleephub

import (
	"net/http"
	"strconv"
	"testing"
)

func TestSecretScanningCustomPatternDryRun(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	repo := s.seedRepo(t, "secret-pattern-dry-run", false)
	rawSeedFile(t, s, repo.Name, "fixture.txt", "test-token-42 test-token-94")
	base := "/api/v3/repos/" + repo.FullName + "/secret-scanning/custom-patterns"

	created := decodeBody(t, s.post(t, base, defaultToken, map[string]interface{}{
		"patterns": []map[string]string{{"name": "Fixture token", "pattern": "test-token-[0-9]+"}},
	}), http.StatusCreated)
	pattern := created["created_patterns"].([]interface{})[0].(map[string]interface{})
	if pattern["state"] != "unpublished" {
		t.Fatalf("pattern state = %v, want unpublished", pattern["state"])
	}
	spec := map[string]interface{}{
		"pattern_id": pattern["id"], "custom_pattern_version": pattern["custom_pattern_version"],
	}
	expectStatus(t, s.post(t, base+"/dry-runs", defaultToken, map[string]interface{}{
		"patterns": []map[string]interface{}{spec, {"pattern_id": pattern["id"], "custom_pattern_version": "stale"}},
	}), http.StatusUnprocessableEntity, "REST response")
	started := decodeBody(t, s.post(t, base+"/dry-runs", defaultToken, map[string]interface{}{
		"patterns": []map[string]interface{}{spec},
	}), http.StatusAccepted)

	s.background.Wait()
	runPath := base + "/dry-runs/" + strconv.Itoa(int(started["dry_run_id"].(float64)))
	run := decodeBody(t, s.get(t, runPath, defaultToken), http.StatusOK)
	result := run["patterns"].([]interface{})[0].(map[string]interface{})
	if run["status"] != "completed" || result["match_count"] != float64(2) {
		t.Fatalf("dry run = %v, want two matches", run)
	}
	expectStatus(t, s.delete(t, runPath, defaultToken), http.StatusConflict, "REST response")
}
