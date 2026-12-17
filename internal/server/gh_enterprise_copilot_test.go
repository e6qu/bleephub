package bleephub

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/e6qu/bleephub/internal/store"
)

func TestEnterpriseCopilotCodingAgentPolicy(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	policy := enterpriseAPI + "/copilot/policies/coding_agent"
	orgs := policy + "/organizations"

	resp := s.put(t, policy, defaultToken, map[string]interface{}{"policy_state": "sideways"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid policy: got %d, want 400", resp.StatusCode)
	}

	// Editing the organization selection before the policy is
	// enabled_for_selected_orgs → 400.
	resp = s.put(t, policy, defaultToken, map[string]interface{}{"policy_state": "enabled_for_all_orgs"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("set policy all orgs: got %d, want 204", resp.StatusCode)
	}
	resp = s.post(t, orgs, defaultToken, map[string]interface{}{"organizations": []string{"ent-copilot-org"}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("add orgs under all-orgs policy: got %d, want 400", resp.StatusCode)
	}

	// With enabled_for_selected_orgs the selection can be edited.
	s.createOrg(t, "ent-copilot-org")
	resp = s.put(t, policy, defaultToken, map[string]interface{}{"policy_state": "enabled_for_selected_orgs"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("set policy selected orgs: got %d, want 204", resp.StatusCode)
	}
	resp = s.post(t, orgs, defaultToken, map[string]interface{}{"organizations": []string{"ent-copilot-org"}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("add orgs: got %d, want 204", resp.StatusCode)
	}
	s.store.Mu.RLock()
	enabled := append([]string(nil), s.store.EnterpriseSettings.CopilotCodingAgentOrgs...)
	s.store.Mu.RUnlock()
	if len(enabled) != 1 || enabled[0] != "ent-copilot-org" {
		t.Fatalf("enabled orgs after add = %v, want [ent-copilot-org]", enabled)
	}

	// Remove via DELETE with a body.
	resp = s.do(t, "DELETE", orgs, defaultToken, map[string]interface{}{"organizations": []string{"ent-copilot-org"}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("remove orgs: got %d, want 204", resp.StatusCode)
	}
	s.store.Mu.RLock()
	remaining := len(s.store.EnterpriseSettings.CopilotCodingAgentOrgs)
	s.store.Mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("enabled orgs after remove = %d, want 0", remaining)
	}

	memberTok := s.createEnterpriseTestUser(t, "ent-copilot-member")
	resp = s.put(t, policy, memberTok, map[string]interface{}{"policy_state": "enabled_for_all_orgs"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner set policy: got %d, want 403", resp.StatusCode)
	}
}

func TestEnterpriseCopilotInTheCloudPolicy(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	const policy = enterpriseAPI + "/copilot/policies/copilot_in_the_cloud"
	const organizations = policy + "/organizations"
	admin := s.store.LookupUserByLogin("admin")
	writer := s.store.CreateToken(admin.ID, "copilot").Value
	billing := s.store.CreateToken(admin.ID, "manage_billing:copilot").Value
	state := map[string]string{"policy_state": "enabled_for_selected_orgs"}
	expectStatus(t, s.put(t, policy, "", state), http.StatusUnauthorized, "anonymous policy write")
	expectStatus(t, s.put(t, policy, billing, state), http.StatusForbidden, "billing-only policy write")
	expectStatus(t, s.put(t, policy, writer, state), http.StatusNoContent, "scoped owner policy write")

	for _, login := range []string{"cloud-explicit", "cloud-matched", "cloud-default", "cloud-disabled"} {
		s.createOrg(t, login)
	}
	const properties = enterpriseAPI + "/org-properties"
	expectStatus(t, s.put(t, properties+"/schema/department", defaultToken, map[string]any{
		"value_type": "multi_select", "allowed_values": []string{"security", "engineering"}, "default_value": []string{"security"},
	}), http.StatusOK, "define the department property")
	expectStatus(t, s.patch(t, properties+"/values", defaultToken, map[string]any{
		"organization_logins": []string{"cloud-matched", "cloud-disabled"},
		"properties":          []store.CustomPropertyValuePayload{{PropertyName: "department", Value: []string{"security", "engineering"}}},
	}), http.StatusNoContent, "assign explicit department values")
	disabled := store.CopilotSeatsDisabled
	if _, err := s.store.CopilotPolicies.SetCopilotOrgPolicy("cloud-disabled", store.CopilotOrgPolicyUpdate{SeatManagementSetting: &disabled}, fixedTestTime); err != nil {
		t.Fatal(err)
	}
	selection := func() []string {
		s.store.Mu.RLock()
		defer s.store.Mu.RUnlock()
		return slices.Clone(s.store.EnterpriseSettings.CopilotCodingAgentOrgs)
	}
	filters := []store.CopilotOrgPropertyFilter{{PropertyName: "department", Values: []string{"security"}}}
	update := map[string]any{"organizations": []string{"cloud-explicit", "cloud-disabled"}, "custom_properties": filters}
	expectStatus(t, s.post(t, organizations, writer, update), http.StatusUnprocessableEntity, "one ineligible explicit organization")
	if got := selection(); len(got) != 0 {
		t.Fatalf("invalid selection partially applied: %v", got)
	}
	update["organizations"] = []string{"CLOUD-EXPLICIT"}
	expectStatus(t, s.post(t, organizations, writer, update), http.StatusNoContent, "explicit login and property matches")
	if got := selection(); !slices.Equal(got, []string{"cloud-explicit", "cloud-matched"}) {
		t.Fatalf("unexpected selection: %v", got)
	}
	expectStatus(t, s.do(t, http.MethodDelete, organizations, writer, map[string]any{"custom_properties": filters}), http.StatusNoContent, "remove property matches")
	if got := selection(); !slices.Equal(got, []string{"cloud-explicit"}) {
		t.Fatalf("unexpected selection after removal: %v", got)
	}
}

func TestEnterpriseCopilotMetricsReports(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	fixedNow := time.Date(2035, time.June, 15, 12, 0, 0, 0, time.UTC)
	previousClock := s.replaceClockNow(func() time.Time { return fixedNow })
	t.Cleanup(func() { s.replaceClockNow(previousClock) })
	yesterday := fixedNow.AddDate(0, 0, -1).Format("2006-01-02")

	for _, path := range []string{
		"/copilot/metrics/reports/enterprise-1-day",
		"/copilot/metrics/reports/users-1-day",
		"/copilot/metrics/reports/user-teams-1-day",
	} {
		// day is a required parameter.
		resp := s.get(t, enterpriseAPI+path, defaultToken)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("%s without day: got %d, want 422", path, resp.StatusCode)
		}
		resp = s.get(t, enterpriseAPI+path+"?day=13-10-2025", defaultToken)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("%s malformed day: got %d, want 422", path, resp.StatusCode)
		}

		// A report can only exist for days that have already happened.
		future := fixedNow.AddDate(0, 0, 7).Format("2006-01-02")
		resp = s.get(t, enterpriseAPI+path+"?day="+future, defaultToken)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s future day: got %d, want 404", path, resp.StatusCode)
		}

		// bleephub records no Copilot usage activity, so the report for any
		// past day is honestly empty in the documented shape.
		resp = s.get(t, enterpriseAPI+path+"?day="+yesterday, defaultToken)
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("%s: got %d, want 200", path, resp.StatusCode)
		}
		report := decodeJSON(t, resp)
		if report["report_day"] != yesterday {
			t.Fatalf("%s report_day = %v, want %s", path, report["report_day"], yesterday)
		}
		links, ok := report["download_links"].([]interface{})
		if !ok {
			t.Fatalf("%s download_links missing or not an array: %v", path, report["download_links"])
		}
		if len(links) != 0 {
			t.Fatalf("%s download_links = %v, want empty (no recorded Copilot activity)", path, links)
		}
	}

	for _, path := range []string{
		"/copilot/metrics/reports/enterprise-28-day/latest",
		"/copilot/metrics/reports/users-28-day/latest",
	} {
		resp := s.get(t, enterpriseAPI+path, defaultToken)
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("%s: got %d, want 200", path, resp.StatusCode)
		}
		report := decodeJSON(t, resp)
		startStr, _ := report["report_start_day"].(string)
		endStr, _ := report["report_end_day"].(string)
		start, err1 := time.Parse("2006-01-02", startStr)
		end, err2 := time.Parse("2006-01-02", endStr)
		if err1 != nil || err2 != nil {
			t.Fatalf("%s report period not dates: %v..%v", path, startStr, endStr)
		}
		// The latest report covers 28 full days ending yesterday.
		if got := end.Sub(start); got != 27*24*time.Hour {
			t.Fatalf("%s report period = %v..%v (span %v), want a 28-day window", path, startStr, endStr, got)
		}
		if endStr != yesterday {
			t.Fatalf("%s report_end_day = %v, want %s", path, endStr, yesterday)
		}
		if links, ok := report["download_links"].([]interface{}); !ok || len(links) != 0 {
			t.Fatalf("%s download_links = %v, want empty array", path, report["download_links"])
		}
	}
}
