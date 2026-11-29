package bleephub

import (
	"fmt"
	"net/http"
	"testing"
)

func TestPersonalIssueCatalogAccountIsolation(t *testing.T) {
	t.Parallel()
	srv := newIsolatedServer(t)
	_, ownerToken := srv.userSurfaceUser(t, "catalog-owner")
	_, otherToken := srv.userSurfaceUser(t, "catalog-other")
	tests := []struct {
		path   string
		create map[string]interface{}
		update map[string]interface{}
		method string
	}{
		{
			path:   "/api/v3/user/issue-types",
			create: map[string]interface{}{"name": "Feature", "color": "green", "is_enabled": true},
			update: map[string]interface{}{"name": "Epic", "is_enabled": true},
			method: http.MethodPut,
		},
		{
			path:   "/api/v3/user/issue-fields",
			create: map[string]interface{}{"name": "Size", "data_type": "number"},
			update: map[string]interface{}{"name": "Estimate", "visibility": "all"},
			method: http.MethodPatch,
		},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			created := srv.post(t, tc.path, ownerToken, tc.create)
			if created.StatusCode != http.StatusOK {
				t.Fatalf("create: got %d, want 200", created.StatusCode)
			}
			item := decodeJSON(t, created)
			if tc.path == "/api/v3/user/issue-fields" && item["visibility"] != "restricted" {
				t.Fatalf("default field visibility = %v", item["visibility"])
			}
			resource := fmt.Sprintf("%s/%.0f", tc.path, item["id"])
			if got := decodeJSONArray(t, srv.get(t, tc.path, otherToken)); len(got) != 0 {
				t.Fatalf("unrelated account's catalog = %v", got)
			}
			resp := srv.delete(t, resource, otherToken)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("unrelated account delete: got %d, want 404", resp.StatusCode)
			}
			if tc.method == http.MethodPut {
				resp = srv.put(t, resource, ownerToken, tc.update)
			} else {
				resp = srv.patch(t, resource, ownerToken, tc.update)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("update: got %d, want 200", resp.StatusCode)
			}
			if got := decodeJSON(t, resp)["name"]; got != tc.update["name"] {
				t.Fatalf("updated name = %v, want %v", got, tc.update["name"])
			}
			resp = srv.delete(t, resource, ownerToken)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("delete: got %d, want 204", resp.StatusCode)
			}
			if got := decodeJSONArray(t, srv.get(t, tc.path, ownerToken)); len(got) != 0 {
				t.Fatalf("owner catalog after deletion = %v", got)
			}
		})
	}
}
