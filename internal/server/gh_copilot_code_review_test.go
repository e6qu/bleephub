package bleephub

import (
	"net/http"
	"testing"

	"github.com/e6qu/bleephub/internal/store"
)

func TestCopilotCodeReviewPolicyAndRunner(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	org := s.createTestOrg(t)
	admin := s.store.LookupUserByLogin("admin")
	const billingToken = "ghp_code_review_billing_fixture"
	s.store.Mu.Lock()
	s.store.Tokens[billingToken] = &store.Token{Value: billingToken, UserID: admin.ID, Scopes: "manage_billing:copilot", CreatedAt: fixedTestTime}
	s.store.Mu.Unlock()
	base := "/api/v3/orgs/" + org + "/copilot"
	policy := base + "/policies/code-review"
	runner := base + "/code-review/runner"
	if got := decodeJSONWithStatus(t, s.get(t, policy, billingToken), http.StatusOK); got["effective_state"] != "disabled" {
		t.Fatalf("initial policy = %v", got)
	}
	requireStatus(t, s.put(t, policy, billingToken, map[string]string{"state": "enabled"}), http.StatusNoContent)
	if got := decodeJSONWithStatus(t, s.get(t, policy, billingToken), http.StatusOK); got["effective_state"] != "enabled" {
		t.Fatalf("enabled policy = %v", got)
	}
	requireStatus(t, s.put(t, runner, billingToken, map[string]string{"runner_type": "labeled"}), http.StatusUnprocessableEntity)
	got := decodeJSONWithStatus(t, s.put(t, runner, billingToken, map[string]interface{}{
		"runner_type": "labeled", "runner_labels": []string{"review"}, "allow_repository_customization": true,
	}), http.StatusOK)
	if got["configured_by"] != "code_review" || got["allow_repository_customization"] != true {
		t.Fatalf("configured runner = %v", got)
	}
	s.store.SetEnterpriseCopilotCodeReviewPolicy("disabled_for_all_organizations")
	conflict := decodeJSONWithStatus(t, s.put(t, policy, billingToken, map[string]string{"state": "enabled"}), http.StatusConflict)
	if conflict["code"] != "POLICY_MANAGED_BY_ENTERPRISE" {
		t.Fatalf("enterprise conflict = %v", conflict)
	}
}

func TestCopilotTeamCustomizationReplacesDocument(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	org := s.createTestOrg(t)
	team := s.store.CreateTeam(org, "Reviewers", store.TeamOptions{})
	url := "/api/v3/orgs/" + org + "/teams/" + team.Slug + "/copilot/customizations"
	requireStatus(t, s.get(t, url, defaultToken), http.StatusNotFound)
	requireStatus(t, s.put(t, url, defaultToken, map[string]interface{}{
		"pluginAssignments": map[string]interface{}{"review@workspace": map[string]string{"state": "defaultEnabled"}},
	}), http.StatusOK)
	if got := decodeJSONWithStatus(t, s.get(t, url, defaultToken), http.StatusOK); got["pluginAssignments"] == nil {
		t.Fatalf("stored customizations = %v", got)
	}
	requireStatus(t, s.put(t, url, defaultToken, map[string]interface{}{"pluginAssignments": []string{}}), http.StatusUnprocessableEntity)
	requireStatus(t, s.put(t, url, defaultToken, map[string]interface{}{}), http.StatusOK)
	if got := decodeJSONWithStatus(t, s.get(t, url, defaultToken), http.StatusOK); len(got) != 0 {
		t.Fatalf("replacement customizations = %v", got)
	}
	requireStatus(t, s.delete(t, url, defaultToken), http.StatusNoContent)
	requireStatus(t, s.get(t, url, defaultToken), http.StatusNotFound)
}
