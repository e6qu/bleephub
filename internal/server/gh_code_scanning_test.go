package bleephub

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/e6qu/bleephub/internal/store"
)

// TestCodeScanningAlertReadsReturnDetachedSnapshots pins STORE-021 for the
// code-scanning family: GetCodeScanningAlert must return a copy, and
// UpdateCodeScanningAlert must still reach the live row.
func TestCodeScanningAlertReadsReturnDetachedSnapshots(t *testing.T) {
	s := newTestServer()
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-detach", "", false)
	alert := s.store.CreateCodeScanningAlert(repo.FullName, "detach-rule", "error", "d", "CodeQL", "guid-1", "open",
		[]store.CodeScanningAlertInstance{{Ref: "refs/heads/main", Path: "a.go"}})

	got := s.store.GetCodeScanningAlert(repo.FullName, alert.Number)
	got.State = store.CodeScanningStateFixed
	got.Instances[0].Path = "hacked.go"
	got.Instances = append(got.Instances, store.CodeScanningAlertInstance{Path: "b.go"})

	again := s.store.GetCodeScanningAlert(repo.FullName, alert.Number)
	if again.State != store.CodeScanningStateOpen {
		t.Fatalf("stored state = %q, want open (getter leaked a live pointer)", again.State)
	}
	if len(again.Instances) != 1 || again.Instances[0].Path != "a.go" {
		t.Fatalf("stored instances mutated through the getter: %+v", again.Instances)
	}

	// `dismissed` is a valid client-set state (github rejects `fixed` from a PATCH).
	if err := s.store.UpdateCodeScanningAlert(again, "dismissed", "false positive", ""); err != nil {
		t.Fatalf("update: %v", err)
	}
	if again.State != store.CodeScanningStateDismissed {
		t.Fatalf("returned snapshot state = %q, want dismissed", again.State)
	}
	if live := s.store.GetCodeScanningAlert(repo.FullName, alert.Number); live.State != store.CodeScanningStateDismissed {
		t.Fatalf("live alert after update = %q, want dismissed", live.State)
	}
}

func TestCodeScanningAlertTestsUsePublicSARIFUpload(t *testing.T) {
	t.Parallel()
	needles := map[string]string{
		"gh_code_scanning_test.go": `s.authedPost("` + `/internal/repos/"+owner+"/"+repo+"/code-scanning/alerts"`,
		"gh_code_scanning.go":      `POST /internal/repos/{owner}/{repo}/code-scanning/alerts`,
	}
	for path, needle := range needles {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if strings.Contains(string(source), needle) {
			t.Fatalf("%s must not create or register code scanning alerts through the internal operator route", path)
		}
	}
}

func TestCodeScanning_ListAndFilter(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-list", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}

	s.seedCodeScanningAlert(t, "admin", "cs-list", "rule-a", "error", "CodeQL")
	s.seedCodeScanningAlert(t, "admin", "cs-list", "rule-b", "warning", "Semgrep")

	resp := s.authedGet(t, "/api/v3/repos/admin/cs-list/code-scanning/alerts")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("list alerts: %d body=%s", resp.StatusCode, b)
	}
	var list []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	resp.Body.Close()
	if len(list) != 2 {
		t.Fatalf("expected 2 alerts, got %d", len(list))
	}

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-list/code-scanning/alerts?severity=error")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("filter by severity: %d body=%s", resp.StatusCode, b)
	}
	var filtered []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&filtered); err != nil {
		t.Fatalf("decode filtered: %v", err)
	}
	resp.Body.Close()
	if len(filtered) != 1 {
		t.Fatalf("expected 1 filtered alert, got %d", len(filtered))
	}

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-list/code-scanning/alerts?tool_name=Semgrep")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("filter by tool_name: %d body=%s", resp.StatusCode, b)
	}
	filtered = nil
	if err := json.NewDecoder(resp.Body).Decode(&filtered); err != nil {
		t.Fatalf("decode filtered: %v", err)
	}
	resp.Body.Close()
	if len(filtered) != 1 {
		t.Fatalf("expected 1 Semgrep alert, got %d", len(filtered))
	}

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-list/code-scanning/alerts?rule=rule-a")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("filter by rule: %d body=%s", resp.StatusCode, b)
	}
	filtered = nil
	if err := json.NewDecoder(resp.Body).Decode(&filtered); err != nil {
		t.Fatalf("decode filtered: %v", err)
	}
	resp.Body.Close()
	if len(filtered) != 1 {
		t.Fatalf("expected 1 rule-a alert, got %d", len(filtered))
	}
}

func TestCodeScanning_GetAndInstances(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-get", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}

	created := s.seedCodeScanningAlert(t, "admin", "cs-get", "rule-get", "error", "CodeQL")
	number := int(created["number"].(float64))

	resp := s.authedGet(t, "/api/v3/repos/admin/cs-get/code-scanning/alerts/"+itoa(number))
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("get alert: %d body=%s", resp.StatusCode, b)
	}
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode alert: %v", err)
	}
	resp.Body.Close()
	if got["number"].(float64) != float64(number) {
		t.Fatalf("expected number %d, got %v", number, got["number"])
	}
	if got["state"] != "open" {
		t.Fatalf("expected state open, got %v", got["state"])
	}

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-get/code-scanning/alerts/"+itoa(number)+"/instances")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("get instances: %d body=%s", resp.StatusCode, b)
	}
	var instances []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&instances); err != nil {
		t.Fatalf("decode instances: %v", err)
	}
	resp.Body.Close()
	if len(instances) != 1 {
		t.Fatalf("expected 1 instance, got %d", len(instances))
	}
}

func TestCodeScanning_AlertInstancesPagination(t *testing.T) {
	s := newTestServer()
	s.registerRoutes()

	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-instances-pg", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}

	sarif := map[string]any{
		"version": "2.1.0",
		"runs": []map[string]any{
			{
				"tool": map[string]any{
					"driver": map[string]any{
						"name": "CodeQL",
						"rules": []map[string]any{
							{
								"id":              "rule-pg",
								"fullDescription": map[string]any{"text": "test description for rule-pg"},
								"properties":      map[string]any{"problem.severity": "error"},
							},
						},
					},
				},
				"results": []map[string]any{
					{
						"ruleId":  "rule-pg",
						"message": map[string]any{"text": "problem here"},
						"locations": []map[string]any{
							{
								"physicalLocation": map[string]any{
									"artifactLocation": map[string]any{"uri": "src/one.js"},
									"region":           map[string]any{"startLine": 10, "endLine": 10, "startColumn": 5, "endColumn": 15},
								},
							},
							{
								"physicalLocation": map[string]any{
									"artifactLocation": map[string]any{"uri": "src/two.js"},
									"region":           map[string]any{"startLine": 20, "endLine": 20, "startColumn": 5, "endColumn": 15},
								},
							},
						},
					},
				},
			},
		},
	}
	sarifBytes, _ := json.Marshal(sarif)
	putFile := pagedJSONRequest(t, s, http.MethodPut, "/api/v3/repos/admin/cs-instances-pg/contents/src/rule-pg.js", defaultToken, map[string]any{
		"message": "add rule-pg source",
		"content": base64.StdEncoding.EncodeToString([]byte("const finding = true;\n")),
	})
	if putFile.Code != http.StatusCreated {
		t.Fatalf("put contents src/rule-pg.js: %d body=%s", putFile.Code, putFile.Body.String())
	}
	var putOut map[string]any
	if err := json.Unmarshal(putFile.Body.Bytes(), &putOut); err != nil {
		t.Fatalf("decode put contents: %v", err)
	}
	commitSHA := putOut["commit"].(map[string]any)["sha"].(string)
	upload := pagedJSONRequest(t, s, http.MethodPost, "/api/v3/repos/admin/cs-instances-pg/code-scanning/sarifs", defaultToken, map[string]any{
		"commit_sha": commitSHA,
		"ref":        "refs/heads/main",
		"sarif":      base64.StdEncoding.EncodeToString(sarifBytes),
	})
	if upload.Code != http.StatusAccepted {
		t.Fatalf("upload SARIF: %d, want 202", upload.Code)
	}

	alertsResp := tokenRequest(s, http.MethodGet, "/api/v3/repos/admin/cs-instances-pg/code-scanning/alerts?rule=rule-pg", defaultToken)
	var alerts []map[string]any
	if err := json.Unmarshal(alertsResp.Body.Bytes(), &alerts); err != nil {
		t.Fatalf("decode alerts: %v", err)
	}
	if len(alerts) != 1 {
		t.Fatalf("uploaded SARIF produced %d alerts, want 1", len(alerts))
	}
	number := int(alerts[0]["number"].(float64))

	base := "/api/v3/repos/admin/cs-instances-pg/code-scanning/alerts/" + itoa(number) + "/instances"
	resp := tokenRequest(s, http.MethodGet, base+"?per_page=1", defaultToken)
	if resp.Code != http.StatusOK {
		t.Fatalf("instances page 1: %d body=%s", resp.Code, resp.Body.String())
	}
	var page1 []map[string]any
	if err := json.Unmarshal(resp.Body.Bytes(), &page1); err != nil {
		t.Fatalf("decode page 1: %v", err)
	}
	if len(page1) != 1 {
		t.Fatalf("page 1 instances = %d, want 1", len(page1))
	}
	if link := resp.Header().Get("Link"); !strings.Contains(link, `rel="next"`) {
		t.Fatalf("page 1 Link = %q, want rel=next", link)
	}

	resp = tokenRequest(s, http.MethodGet, base+"?per_page=1&page=2", defaultToken)
	if resp.Code != http.StatusOK {
		t.Fatalf("instances page 2: %d body=%s", resp.Code, resp.Body.String())
	}
	var page2 []map[string]any
	if err := json.Unmarshal(resp.Body.Bytes(), &page2); err != nil {
		t.Fatalf("decode page 2: %v", err)
	}
	if len(page2) != 1 {
		t.Fatalf("page 2 instances = %d, want 1", len(page2))
	}
	path1, _ := page1[0]["location"].(map[string]any)["path"].(string)
	path2, _ := page2[0]["location"].(map[string]any)["path"].(string)
	if path1 == path2 {
		t.Fatalf("page 2 returned the same instance %q as page 1", path2)
	}
}

func TestCodeScanning_PatchDismiss(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-patch", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}

	created := s.seedCodeScanningAlert(t, "admin", "cs-patch", "rule-patch", "error", "CodeQL")
	number := int(created["number"].(float64))

	patch, _ := json.Marshal(map[string]any{"state": "dismissed", "dismissed_reason": "false positive"})
	req, _ := http.NewRequest("PATCH", s.baseURL+"/api/v3/repos/admin/cs-patch/code-scanning/alerts/"+itoa(number), bytes.NewReader(patch))
	req.Header.Set("Authorization", "Bearer "+defaultToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("patch alert: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("patch alert: %d body=%s", resp.StatusCode, b)
	}
	var updated map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		t.Fatalf("decode patched: %v", err)
	}
	resp.Body.Close()
	if updated["state"] != "dismissed" {
		t.Fatalf("expected dismissed, got %v", updated["state"])
	}
	if updated["dismissed_reason"] != "false positive" {
		t.Fatalf("expected false_positive, got %v", updated["dismissed_reason"])
	}

	patch, _ = json.Marshal(map[string]any{"state": "open"})
	req, _ = http.NewRequest("PATCH", s.baseURL+"/api/v3/repos/admin/cs-patch/code-scanning/alerts/"+itoa(number), bytes.NewReader(patch))
	req.Header.Set("Authorization", "Bearer "+defaultToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("reopen alert: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("reopen alert: %d body=%s", resp.StatusCode, b)
	}
	var reopened map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&reopened); err != nil {
		t.Fatalf("decode reopened: %v", err)
	}
	resp.Body.Close()
	if reopened["state"] != "open" {
		t.Fatalf("expected open after reopen, got %v", reopened["state"])
	}
}

func TestCodeScanning_InvalidDismissedReason(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-invalid", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}

	created := s.seedCodeScanningAlert(t, "admin", "cs-invalid", "rule-invalid", "error", "CodeQL")
	number := int(created["number"].(float64))

	patch, _ := json.Marshal(map[string]any{"state": "dismissed", "dismissed_reason": "not_a_reason"})
	req, _ := http.NewRequest("PATCH", s.baseURL+"/api/v3/repos/admin/cs-invalid/code-scanning/alerts/"+itoa(number), bytes.NewReader(patch))
	req.Header.Set("Authorization", "Bearer "+defaultToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("patch alert: %v", err)
	}
	if resp.StatusCode != http.StatusUnprocessableEntity {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("expected 422, got %d body=%s", resp.StatusCode, b)
	}
	resp.Body.Close()
}

// A client cannot PATCH an alert to state "fixed"; only the scanner marks an
// alert fixed, so the alert-update endpoint accepts only open/dismissed.
func TestCodeScanning_PatchRejectsClientFixed(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	s.store.CreateRepo(s.store.UsersByLogin["admin"], "cs-fixed", "", false)
	created := s.seedCodeScanningAlert(t, "admin", "cs-fixed", "rule-fixed", "error", "CodeQL")
	number := int(created["number"].(float64))

	patch, _ := json.Marshal(map[string]any{"state": "fixed"})
	req, _ := http.NewRequest("PATCH", s.baseURL+"/api/v3/repos/admin/cs-fixed/code-scanning/alerts/"+itoa(number), bytes.NewReader(patch))
	req.Header.Set("Authorization", "Bearer "+defaultToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("patch alert: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("client state=fixed: expected 422, got %d body=%s", resp.StatusCode, b)
	}
}

func TestCodeScanning_SARIFUploadCreatesAlerts(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-sarif", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}

	sarif := map[string]any{
		"version": "2.1.0",
		"runs": []map[string]any{
			{
				"tool": map[string]any{
					"driver": map[string]any{"name": "CodeQL"},
				},
				"results": []map[string]any{
					{
						"ruleId":  "js/zipslip",
						"message": map[string]any{"text": "Arbitrary file write during zip extraction"},
						"locations": []map[string]any{
							{
								"physicalLocation": map[string]any{
									"artifactLocation": map[string]any{"uri": "src/zip.js"},
									"region":           map[string]any{"startLine": 5, "endLine": 5, "startColumn": 1, "endColumn": 10},
								},
							},
						},
					},
					{
						"ruleId":  "js/sql-injection",
						"message": map[string]any{"text": "SQL injection risk"},
						"locations": []map[string]any{
							{
								"physicalLocation": map[string]any{
									"artifactLocation": map[string]any{"uri": "src/db.js"},
									"region":           map[string]any{"startLine": 12, "endLine": 12, "startColumn": 3, "endColumn": 20},
								},
							},
						},
					},
				},
			},
		},
	}
	sarifBytes, _ := json.Marshal(sarif)
	commitSHA := s.putRepoFile(t, repo.FullName, "src/zip.js", "export const zip = true;\n", "add scanned source")
	body, _ := json.Marshal(map[string]any{
		"commit_sha": commitSHA,
		"ref":        "refs/heads/main",
		"sarif":      base64.StdEncoding.EncodeToString(sarifBytes),
	})

	resp, err := s.authedPost("/api/v3/repos/admin/cs-sarif/code-scanning/sarifs", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("sarif upload: %v", err)
	}
	if resp.StatusCode != http.StatusAccepted {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("sarif upload: %d body=%s", resp.StatusCode, b)
	}
	var upload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&upload); err != nil {
		t.Fatalf("decode upload: %v", err)
	}
	resp.Body.Close()
	if upload["id"] == "" || upload["url"] == "" {
		t.Fatalf("expected upload id and url, got %+v", upload)
	}

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-sarif/code-scanning/alerts")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("list after upload: %d body=%s", resp.StatusCode, b)
	}
	var alerts []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&alerts); err != nil {
		t.Fatalf("decode alerts: %v", err)
	}
	resp.Body.Close()
	if len(alerts) != 2 {
		t.Fatalf("expected 2 alerts from SARIF, got %d", len(alerts))
	}

	uploadID := upload["id"].(string)
	resp = s.authedGet(t, "/api/v3/repos/admin/cs-sarif/code-scanning/sarifs/"+uploadID)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("get upload: %d body=%s", resp.StatusCode, b)
	}
	var gotUpload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&gotUpload); err != nil {
		t.Fatalf("decode upload: %v", err)
	}
	resp.Body.Close()
	if gotUpload["processing_status"] != "complete" {
		t.Fatalf("expected upload processing_status complete, got %v", gotUpload["processing_status"])
	}

	for name, coordinate := range map[string]map[string]any{
		"missing ref":    {"commit_sha": commitSHA, "ref": "", "sarif": base64.StdEncoding.EncodeToString(sarifBytes)},
		"unknown commit": {"commit_sha": strings.Repeat("f", 40), "ref": "refs/heads/main", "sarif": base64.StdEncoding.EncodeToString(sarifBytes)},
	} {
		t.Run(name, func(t *testing.T) {
			invalidBody, _ := json.Marshal(coordinate)
			invalid, err := s.authedPost("/api/v3/repos/admin/cs-sarif/code-scanning/sarifs", "application/json", bytes.NewReader(invalidBody))
			if err != nil {
				t.Fatal(err)
			}
			defer invalid.Body.Close()
			if invalid.StatusCode != http.StatusUnprocessableEntity {
				body, _ := io.ReadAll(invalid.Body)
				t.Fatalf("invalid coordinate = %d body=%s, want 422", invalid.StatusCode, body)
			}
		})
	}
}

// A rule's numeric SARIF `security-severity` score buckets into GitHub's
// low/medium/high/critical rule.security_severity_level on the alert.
func TestCodeScanning_SARIFSecuritySeverityLevel(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-sev", "", false)

	sarif := map[string]any{
		"version": "2.1.0",
		"runs": []map[string]any{
			{
				"tool": map[string]any{
					"driver": map[string]any{
						"name": "CodeQL",
						"rules": []map[string]any{
							{
								"id":         "js/sql-injection",
								"properties": map[string]any{"security-severity": "8.5"},
							},
						},
					},
				},
				"results": []map[string]any{
					{
						"ruleId":  "js/sql-injection",
						"message": map[string]any{"text": "SQL injection risk"},
						"locations": []map[string]any{
							{
								"physicalLocation": map[string]any{
									"artifactLocation": map[string]any{"uri": "src/db.js"},
									"region":           map[string]any{"startLine": 12, "endLine": 12, "startColumn": 3, "endColumn": 20},
								},
							},
						},
					},
				},
			},
		},
	}
	sarifBytes, _ := json.Marshal(sarif)
	commitSHA := s.putRepoFile(t, repo.FullName, "src/db.js", "const q = true;\n", "add scanned source")
	body, _ := json.Marshal(map[string]any{
		"commit_sha": commitSHA,
		"ref":        "refs/heads/main",
		"sarif":      base64.StdEncoding.EncodeToString(sarifBytes),
	})
	resp, err := s.authedPost("/api/v3/repos/admin/cs-sev/code-scanning/sarifs", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("sarif upload: %v", err)
	}
	if resp.StatusCode != http.StatusAccepted {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("sarif upload: %d body=%s", resp.StatusCode, b)
	}
	resp.Body.Close()

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-sev/code-scanning/alerts")
	var alerts []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&alerts); err != nil {
		t.Fatalf("decode alerts: %v", err)
	}
	resp.Body.Close()
	if len(alerts) != 1 {
		t.Fatalf("expected 1 alert, got %d", len(alerts))
	}
	rule, _ := alerts[0]["rule"].(map[string]any)
	if rule["security_severity_level"] != "high" {
		t.Errorf("rule.security_severity_level = %v, want high (8.5)", rule["security_severity_level"])
	}
}

func TestCodeScanning_CompressedSARIFTracksEachUpload(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-compressed", "", false)
	if repo == nil {
		t.Fatal("create repository")
	}
	sha := s.putRepoFile(t, repo.FullName, "src/main.go", "package main\n", "add source")
	path := "/api/v3/repos/" + repo.FullName + "/code-scanning"
	delivered := make(chan map[string]any, 2)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event struct {
			Action   string         `json:"action"`
			Analysis map[string]any `json:"code_scanning_analysis"`
		}
		err := json.NewDecoder(r.Body).Decode(&event)
		if err != nil || r.Header.Get("X-GitHub-Event") != "code_scanning_analysis" || event.Action != "completed" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		delivered <- event.Analysis
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	s.store.CreateHook(repo.FullName, receiver.URL, "", "json", "0", []string{"code_scanning_analysis"}, true)

	var data bytes.Buffer
	writer := gzip.NewWriter(&data)
	if _, err := io.WriteString(writer, `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"CodeQL","guid":"c5a1763f-bd0e-470f-8bf2-f79ea9165656"}},"results":[]}]}`); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	var ids []string
	for _, ref := range []string{"refs/heads/main", "refs/pull/42/head"} {
		resp := s.do(t, http.MethodPost, path+"/sarifs", defaultToken, map[string]string{
			"commit_sha": sha,
			"ref":        ref,
			"sarif":      base64.StdEncoding.EncodeToString(data.Bytes()),
		})
		var upload map[string]string
		err := json.NewDecoder(resp.Body).Decode(&upload)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusAccepted || upload["id"] == "" {
			t.Fatalf("upload = %d, %v, %v", resp.StatusCode, upload, err)
		}
		ids = append(ids, upload["id"])
	}
	if ids[0] == ids[1] {
		t.Fatalf("two uploads at the same instant were issued %q", ids[0])
	}
	list := func(path string, want ...string) {
		t.Helper()
		response := s.authedGet(t, path)
		defer response.Body.Close()
		var analyses []struct {
			SARIFID string `json:"sarif_id"`
		}
		err := json.NewDecoder(response.Body).Decode(&analyses)
		if err != nil || response.StatusCode != http.StatusOK || len(analyses) != len(want) {
			t.Fatalf("list %s = %d, %v, %v", path, response.StatusCode, analyses, err)
		}
		for i, analysis := range analyses {
			if analysis.SARIFID != want[i] {
				t.Fatalf("list %s = %v, want %v", path, analyses, want)
			}
		}
	}
	for _, id := range ids {
		status := s.authedGet(t, path+"/sarifs/"+id)
		var body map[string]any
		err := json.NewDecoder(status.Body).Decode(&body)
		status.Body.Close()
		if err != nil || status.StatusCode != http.StatusOK || body["processing_status"] != "complete" {
			t.Fatalf("status = %d, %v, %v", status.StatusCode, body, err)
		}
		location, err := url.Parse(body["analyses_url"].(string))
		if err != nil {
			t.Fatal(err)
		}
		list(location.RequestURI(), id)
	}
	list(path+"/analyses?direction=asc", ids...)
	list(path+"/analyses?ref=main&tool_guid=c5a1763f-bd0e-470f-8bf2-f79ea9165656", ids[0])
	list(path+"/analyses?pr=42", ids[1])
	list(path + "/analyses?tool_guid=unknown")

	seen := map[string]bool{}
	for range ids {
		select {
		case event := <-delivered:
			id, _ := event["sarif_id"].(string)
			if event["conclusion"] != "success" || event["commit_sha"] != sha || event["analyses_url"] != codeScanningSARIFAnalysesURL(s.baseURL, repo.FullName, id) {
				t.Fatalf("unexpected completion event: %v", event)
			}
			seen[id] = true
		case <-time.After(5 * time.Second):
			t.Fatal("missing scan-completion webhook")
		}
	}
	if !seen[ids[0]] || !seen[ids[1]] {
		t.Fatalf("completion events = %v, want %v", seen, ids)
	}
}

func TestCodeScanning_SARIFUploadCreatesAnalysisWithoutFindings(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-sarif-clean", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}
	commitSHA := s.putRepoFile(t, repo.FullName, "src/clean.js", "export const clean = true;\n", "add clean source")
	sarifBytes, err := json.Marshal(map[string]any{
		"version": "2.1.0",
		"runs": []map[string]any{{
			"tool":    map[string]any{"driver": map[string]any{"name": "CodeQL"}},
			"results": []map[string]any{},
		}},
	})
	if err != nil {
		t.Fatalf("marshal SARIF: %v", err)
	}
	body, err := json.Marshal(map[string]any{
		"commit_sha": commitSHA,
		"ref":        "refs/heads/main",
		"sarif":      base64.StdEncoding.EncodeToString(sarifBytes),
	})
	if err != nil {
		t.Fatalf("marshal upload: %v", err)
	}
	resp, err := s.authedPost("/api/v3/repos/admin/cs-sarif-clean/code-scanning/sarifs", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("upload SARIF: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		responseBody, _ := io.ReadAll(resp.Body)
		t.Fatalf("upload SARIF = %d body=%s, want 202", resp.StatusCode, responseBody)
	}

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-sarif-clean/code-scanning/analyses")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		responseBody, _ := io.ReadAll(resp.Body)
		t.Fatalf("list analyses = %d body=%s, want 200", resp.StatusCode, responseBody)
	}
	var analyses []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&analyses); err != nil {
		t.Fatalf("decode analyses: %v", err)
	}
	if len(analyses) != 1 {
		t.Fatalf("analyses = %d, want one clean analysis", len(analyses))
	}
	if analyses[0]["results_count"] != float64(0) || analyses[0]["commit_sha"] != commitSHA {
		t.Fatalf("clean analysis = %+v, want zero findings at commit %s", analyses[0], commitSHA)
	}
}

func TestCodeScanning_SARIFUploadCreatesEveryRun(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-sarif-runs", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}
	commitSHA := s.putRepoFile(t, repo.FullName, "src/multi.js", "export const multi = true;\n", "add multi-run source")
	sarifBytes, err := json.Marshal(map[string]any{
		"version": "2.1.0",
		"runs": []map[string]any{
			{
				"tool":    map[string]any{"driver": map[string]any{"name": "CodeQL-JavaScript"}},
				"results": []map[string]any{},
			},
			{
				"tool": map[string]any{"driver": map[string]any{"name": "CodeQL-Go"}},
				"results": []map[string]any{{
					"ruleId":  "go/path-injection",
					"message": map[string]any{"text": "Path injection"},
				}},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal SARIF: %v", err)
	}
	body, err := json.Marshal(map[string]any{
		"commit_sha": commitSHA,
		"ref":        "refs/heads/main",
		"sarif":      base64.StdEncoding.EncodeToString(sarifBytes),
	})
	if err != nil {
		t.Fatalf("marshal upload: %v", err)
	}
	resp, err := s.authedPost("/api/v3/repos/admin/cs-sarif-runs/code-scanning/sarifs", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("upload SARIF: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		responseBody, _ := io.ReadAll(resp.Body)
		t.Fatalf("upload SARIF = %d body=%s, want 202", resp.StatusCode, responseBody)
	}

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-sarif-runs/code-scanning/analyses")
	defer resp.Body.Close()
	var analyses []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&analyses); err != nil {
		t.Fatalf("decode analyses: %v", err)
	}
	if len(analyses) != 2 {
		t.Fatalf("analyses = %d, want one analysis for each SARIF run", len(analyses))
	}
	tools := map[string]bool{}
	for _, analysis := range analyses {
		tool, _ := analysis["tool"].(map[string]any)
		tools[tool["name"].(string)] = true
	}
	if !tools["CodeQL-JavaScript"] || !tools["CodeQL-Go"] {
		t.Fatalf("analysis tools = %+v, want both SARIF runs", tools)
	}

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-sarif-runs/code-scanning/alerts")
	defer resp.Body.Close()
	var alerts []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&alerts); err != nil {
		t.Fatalf("decode alerts: %v", err)
	}
	if len(alerts) != 1 || alerts[0]["rule"].(map[string]any)["id"] != "go/path-injection" {
		t.Fatalf("alerts = %+v, want the finding from the second SARIF run", alerts)
	}
}

func TestCodeScanning_Analyses(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-analyses", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}

	analysis := s.store.CreateCodeScanningAnalysis(repo.FullName, "refs/heads/main", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "key", "cat", "CodeQL", "c7a7c45a-8a3c-4f6e-9b5c-1d3c01234567")

	resp := s.authedGet(t, "/api/v3/repos/admin/cs-analyses/code-scanning/analyses")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("list analyses: %d body=%s", resp.StatusCode, b)
	}
	var list []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("decode analyses: %v", err)
	}
	resp.Body.Close()
	if len(list) != 1 {
		t.Fatalf("expected 1 analysis, got %d", len(list))
	}

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-analyses/code-scanning/analyses/"+itoa(analysis.ID))
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("get analysis: %d body=%s", resp.StatusCode, b)
	}
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode analysis: %v", err)
	}
	resp.Body.Close()
	if got["id"].(float64) != float64(analysis.ID) {
		t.Fatalf("expected analysis id %d, got %v", analysis.ID, got["id"])
	}

	req, _ := http.NewRequest("DELETE", s.baseURL+"/api/v3/repos/admin/cs-analyses/code-scanning/analyses/"+itoa(analysis.ID), nil)
	req.Header.Set("Authorization", "Bearer "+defaultToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("delete analysis: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("delete analysis: %d body=%s", resp.StatusCode, b)
	}
	var delBody map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&delBody); err != nil {
		t.Fatalf("decode deletion body: %v", err)
	}
	resp.Body.Close()
	// code-scanning-analysis-deletion carries both members; deleting the last
	// analysis of the set leaves nothing to chain to, so both are null.
	for _, k := range []string{"next_analysis_url", "confirm_delete_url"} {
		if v, ok := delBody[k]; !ok || v != nil {
			t.Fatalf("deletion body %s = %v (present=%v), want null", k, v, ok)
		}
	}

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-analyses/code-scanning/analyses/"+itoa(analysis.ID))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d", resp.StatusCode)
	}
	resp.Body.Close()
}

// When the set still has analyses, the deletion body's next_analysis_url points
// to the next deletable analysis and confirm_delete_url carries ?confirm_delete,
// per code-scanning-analysis-deletion.
func TestCodeScanning_DeleteAnalysisChain(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-chain", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}
	// Three analyses in the same (ref, tool) set so that deleting one leaves at
	// least two — enough for next_analysis_url (no confirmation) to be non-null.
	a1 := s.store.CreateCodeScanningAnalysis(repo.FullName, "refs/heads/main", "1111111111111111111111111111111111111111", "key", "cat", "CodeQL", "g1")
	_ = s.store.CreateCodeScanningAnalysis(repo.FullName, "refs/heads/main", "2222222222222222222222222222222222222222", "key", "cat", "CodeQL", "g2")
	_ = s.store.CreateCodeScanningAnalysis(repo.FullName, "refs/heads/main", "3333333333333333333333333333333333333333", "key", "cat", "CodeQL", "g3")

	req, _ := http.NewRequest("DELETE", s.baseURL+"/api/v3/repos/admin/cs-chain/code-scanning/analyses/"+itoa(a1.ID), nil)
	req.Header.Set("Authorization", "Bearer "+defaultToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("delete analysis: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("delete analysis: %d body=%s", resp.StatusCode, b)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode deletion body: %v", err)
	}
	resp.Body.Close()
	next, _ := body["next_analysis_url"].(string)
	if !strings.Contains(next, "/code-scanning/analyses/") {
		t.Errorf("next_analysis_url = %v, want a chained analysis URL", body["next_analysis_url"])
	}
	confirm, _ := body["confirm_delete_url"].(string)
	if !strings.HasSuffix(confirm, "?confirm_delete") {
		t.Errorf("confirm_delete_url = %v, want ?confirm_delete suffix", body["confirm_delete_url"])
	}
}

func (s *isolatedServer) patchDefaultSetup(t *testing.T, repoKey string, body map[string]any) *http.Response {
	t.Helper()
	payload, _ := json.Marshal(body)
	req, _ := http.NewRequest("PATCH", s.baseURL+"/api/v3/repos/"+repoKey+"/code-scanning/default-setup", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+defaultToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("patch default setup: %v", err)
	}
	return resp
}

func (s *isolatedServer) getDefaultSetup(t *testing.T, repoKey string) map[string]any {
	t.Helper()
	resp := s.authedGet(t, "/api/v3/repos/"+repoKey+"/code-scanning/default-setup")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("get default setup: %d body=%s", resp.StatusCode, b)
	}
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode default setup: %v", err)
	}
	resp.Body.Close()
	return got
}

func TestCodeScanning_DefaultSetup(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-default", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}
	// Real repository content: languages are detected from the git tree.
	stor := s.store.GitStorages[repo.FullName]
	if _, err := initRepoWithFiles(stor, repo.DefaultBranch, "init", map[string]string{
		"main.go":                  "package main\n\nfunc main() {}\n",
		"tool/script.py":           "print('hi')\n",
		".github/workflows/ci.yml": "name: ci\non: push\njobs: {}\n",
	}, repoSignature("admin", "admin@bleephub.local")); err != nil {
		t.Fatalf("init repo files: %v", err)
	}

	got := s.getDefaultSetup(t, "admin/cs-default")
	if got["state"] != "not-configured" {
		t.Fatalf("expected not-configured before enabling, got %v", got["state"])
	}
	if langs, ok := got["languages"].([]any); !ok || len(langs) != 0 {
		t.Fatalf("expected empty languages before enabling, got %v", got["languages"])
	}
	if got["updated_at"] != nil {
		t.Fatalf("expected null updated_at before enabling, got %v", got["updated_at"])
	}

	// Changing options while default setup is disabled is a state conflict.
	resp := s.patchDefaultSetup(t, "admin/cs-default", map[string]any{"query_suite": "extended"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("patch without enabling: %d want 409", resp.StatusCode)
	}

	// Enable with an explicit query suite; the 200 body is the documented
	// empty object.
	resp = s.patchDefaultSetup(t, "admin/cs-default", map[string]any{"state": "configured", "query_suite": "extended"})
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("enable default setup: %d body=%s", resp.StatusCode, b)
	}
	var patchBody map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&patchBody); err != nil {
		t.Fatalf("decode patch body: %v", err)
	}
	resp.Body.Close()
	if len(patchBody) != 0 {
		t.Fatalf("expected empty object body, got %v", patchBody)
	}

	got = s.getDefaultSetup(t, "admin/cs-default")
	if got["state"] != "configured" {
		t.Fatalf("expected configured, got %v", got["state"])
	}
	if got["query_suite"] != "extended" {
		t.Fatalf("expected query_suite extended, got %v", got["query_suite"])
	}
	if got["schedule"] != "weekly" {
		t.Fatalf("expected weekly schedule, got %v", got["schedule"])
	}
	updatedAt, _ := got["updated_at"].(string)
	if _, err := time.Parse(time.RFC3339, updatedAt); err != nil {
		t.Fatalf("updated_at %q is not RFC 3339: %v", got["updated_at"], err)
	}
	langs := make([]string, 0)
	for _, l := range got["languages"].([]any) {
		langs = append(langs, l.(string))
	}
	if want := []string{"actions", "go", "python"}; !reflect.DeepEqual(langs, want) {
		t.Fatalf("derived languages = %v want %v", langs, want)
	}

	// Explicit languages override detection.
	resp = s.patchDefaultSetup(t, "admin/cs-default", map[string]any{"languages": []string{"go"}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch languages: %d", resp.StatusCode)
	}
	got = s.getDefaultSetup(t, "admin/cs-default")
	if l, _ := got["languages"].([]any); len(l) != 1 || l[0] != "go" {
		t.Fatalf("expected languages [go], got %v", got["languages"])
	}
	// query_suite persisted across the partial update.
	if got["query_suite"] != "extended" {
		t.Fatalf("expected query_suite extended after partial update, got %v", got["query_suite"])
	}

	resp = s.patchDefaultSetup(t, "admin/cs-default", map[string]any{"languages": []string{"cobol"}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid language: %d want 422", resp.StatusCode)
	}

	resp = s.patchDefaultSetup(t, "admin/cs-default", map[string]any{"state": "not-configured"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable default setup: %d", resp.StatusCode)
	}
	got = s.getDefaultSetup(t, "admin/cs-default")
	if got["state"] != "not-configured" {
		t.Fatalf("expected not-configured after disable, got %v", got["state"])
	}

	resp = s.patchDefaultSetup(t, "admin/cs-default", map[string]any{"state": "not-configured"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("double disable: %d want 409", resp.StatusCode)
	}
}

// Enabling fails when the repository has no CodeQL-supported languages to analyze.
func TestCodeScanning_DefaultSetupNoLanguages(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-default-empty", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}
	resp := s.patchDefaultSetup(t, "admin/cs-default-empty", map[string]any{"state": "configured"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("enable on empty repo: %d want 422", resp.StatusCode)
	}
}

func TestCodeScanning_404(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	admin := s.store.UsersByLogin["admin"]
	repo := s.store.CreateRepo(admin, "cs-404", "", false)
	if repo == nil {
		t.Fatal("create repo failed")
	}

	resp := s.authedGet(t, "/api/v3/repos/admin/cs-404/code-scanning/alerts/999")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 alert, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = s.authedGet(t, "/api/v3/repos/admin/does-not-exist/code-scanning/alerts")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 repo, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-404/code-scanning/analyses/999")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 analysis, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = s.authedGet(t, "/api/v3/repos/admin/cs-404/code-scanning/sarifs/nonexistent")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 sarif, got %d", resp.StatusCode)
	}
	resp.Body.Close()
}
