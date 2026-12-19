package bleephub

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/e6qu/bleephub/internal/store"
)

func TestEnterpriseBillingBudgetAndCostCenterJourney(t *testing.T) {
	s := newTestServer()
	s.registerGHEnterpriseBillingRoutes()
	admin := s.store.LookupUserByLogin("admin")
	org := s.store.CreateOrg(admin, "billing-enterprise-org", "Billing Enterprise Org", "")
	repo := s.store.CreateOrgRepo(org, admin, "service", "", false)
	if org == nil || repo == nil {
		t.Fatal("seed enterprise billing resources")
	}
	team := s.store.CreateEnterpriseTeam("Billing Team", "", "", nil, "")
	base := "/api/v3/enterprises/bleephub/settings/billing"

	rec := enterpriseActionsRequest(t, s, http.MethodPost, base+"/cost-centers", map[string]interface{}{
		"name": "Engineering",
	})
	center := decodeRecorderObject(t, rec)
	if rec.Code != http.StatusOK || center["name"] != "Engineering" {
		t.Fatalf("create cost center = %d %#v", rec.Code, center)
	}
	centerID := center["id"].(string)

	rec = enterpriseActionsRequest(t, s, http.MethodPost, base+"/cost-centers/"+centerID+"/resource",
		map[string]interface{}{
			"users": []string{"admin"}, "organizations": []string{org.Login},
			"repositories": []string{repo.FullName}, "enterprise_teams": []string{team.Slug},
		})
	if got := decodeRecorderObject(t, rec); rec.Code != http.StatusOK || got["reassigned_resources"] == nil {
		t.Fatalf("add resources = %d %#v", rec.Code, got)
	}
	rec = enterpriseActionsRequest(t, s, http.MethodGet, base+"/cost-centers/"+centerID, nil)
	center = decodeRecorderObject(t, rec)
	if resources := center["resources"].([]interface{}); rec.Code != http.StatusOK || len(resources) != 4 {
		t.Fatalf("get cost center = %d %#v", rec.Code, center)
	}

	rec = enterpriseActionsRequest(t, s, http.MethodPost, base+"/budgets", map[string]interface{}{
		"budget_amount": 250, "prevent_further_usage": false, "budget_scope": "cost_center",
		"budget_entity_name": centerID, "budget_type": "ProductPricing", "budget_product_sku": "actions",
		"budget_alerting": map[string]interface{}{"will_alert": true, "alert_recipients": []string{"admin"}},
	})
	created := decodeRecorderObject(t, rec)
	if rec.Code != http.StatusOK {
		t.Fatalf("create budget = %d %#v", rec.Code, created)
	}
	budgetID := created["budget"].(map[string]interface{})["id"].(string)
	rec = enterpriseActionsRequest(t, s, http.MethodGet, base+"/budgets/"+budgetID, nil)
	if got := decodeRecorderObject(t, rec); rec.Code != http.StatusOK || got["budget_entity_id"] != centerID {
		t.Fatalf("get cost-center budget = %d %#v, want center ID %s", rec.Code, got, centerID)
	}
	rec = enterpriseActionsRequest(t, s, http.MethodGet, base+"/budgets?scope=cost_center", nil)
	if got := decodeRecorderObject(t, rec); rec.Code != http.StatusOK || got["budgets"].([]interface{})[0].(map[string]interface{})["budget_entity_id"] != centerID {
		t.Fatalf("list cost-center budgets = %d %#v, want center ID %s", rec.Code, got, centerID)
	}
	rec = enterpriseActionsRequest(t, s, http.MethodGet, base+"/budgets?page="+strconv.Itoa(math.MaxInt), nil)
	if got := decodeRecorderObject(t, rec); rec.Code != http.StatusOK || len(got["budgets"].([]interface{})) != 0 || got["has_next_page"] != false {
		t.Fatalf("list budgets beyond the last page = %d %#v", rec.Code, got)
	}
	rec = enterpriseActionsRequest(t, s, http.MethodPatch, base+"/budgets/"+budgetID,
		map[string]interface{}{"budget_amount": 400})
	updated := decodeRecorderObject(t, rec)
	if rec.Code != http.StatusOK ||
		updated["budget"].(map[string]interface{})["budget_amount"] != float64(400) {
		t.Fatalf("update budget = %d %#v", rec.Code, updated)
	}

	rec = enterpriseActionsRequest(t, s, http.MethodDelete, base+"/cost-centers/"+centerID+"/resource",
		map[string]interface{}{"users": []string{"admin"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("remove resource = %d %q", rec.Code, rec.Body.String())
	}
	rec = enterpriseActionsRequest(t, s, http.MethodDelete, base+"/budgets/"+budgetID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete budget = %d %q", rec.Code, rec.Body.String())
	}
	rec = enterpriseActionsRequest(t, s, http.MethodDelete, base+"/cost-centers/"+centerID, nil)
	if got := decodeRecorderObject(t, rec); rec.Code != http.StatusOK || got["costCenterState"] != "CostCenterArchived" {
		t.Fatalf("archive cost center = %d %#v", rec.Code, got)
	}
	rec = enterpriseActionsRequest(t, s, http.MethodGet, base+"/cost-centers?state=deleted", nil)
	if rows := decodeRecorderObject(t, rec)["costCenters"].([]interface{}); len(rows) != 1 {
		t.Fatalf("list archived cost centers = %q", rec.Body.String())
	}
}

func TestEnterpriseBillingCostCenterReassignmentAndMultiUserStates(t *testing.T) {
	s := newTestServer()
	s.registerGHEnterpriseBillingRoutes()
	base := "/api/v3/enterprises/bleephub/settings/billing"
	createCenter := func(name string) string {
		rec := enterpriseActionsRequest(t, s, http.MethodPost, base+"/cost-centers",
			map[string]interface{}{"name": name})
		return decodeRecorderObject(t, rec)["id"].(string)
	}
	first, second := createCenter("First"), createCenter("Second")
	requireResource := func(id string) map[string]interface{} {
		rec := enterpriseActionsRequest(t, s, http.MethodPost, base+"/cost-centers/"+id+"/resource",
			map[string]interface{}{"users": []string{"admin"}})
		if rec.Code != http.StatusOK {
			t.Fatalf("add user to %s = %d %q", id, rec.Code, rec.Body.String())
		}
		return decodeRecorderObject(t, rec)
	}
	requireResource(first)
	reassigned := requireResource(second)["reassigned_resources"].([]interface{})
	if len(reassigned) != 1 || reassigned[0].(map[string]interface{})["previous_cost_center"] != "First" {
		t.Fatalf("reassignment response = %#v", reassigned)
	}

	rec := enterpriseActionsRequest(t, s, http.MethodPost, base+"/budgets", map[string]interface{}{
		"budget_amount": 1000, "prevent_further_usage": true, "budget_scope": "multi_user_customer",
		"budget_entity_name": "", "budget_type": "BundlePricing", "budget_product_sku": "ai_credits",
		"budget_alerting": map[string]interface{}{"will_alert": false, "alert_recipients": []string{}},
	})
	budgetID := decodeRecorderObject(t, rec)["budget"].(map[string]interface{})["id"].(string)
	rec = enterpriseActionsRequest(t, s, http.MethodGet,
		base+"/budgets/"+budgetID+"/user-states?user=admin&threshold_upper_bound=0", nil)
	states := decodeRecorderObject(t, rec)
	if rec.Code != http.StatusOK || states["total_count"] != float64(1) {
		t.Fatalf("user states = %d %#v", rec.Code, states)
	}
	rec = enterpriseActionsRequest(t, s, http.MethodGet,
		base+"/budgets/"+budgetID+"/user-states?user=admin&page="+strconv.Itoa(math.MaxInt)+"&per_page=1000", nil)
	states = decodeRecorderObject(t, rec)
	if rec.Code != http.StatusOK || len(states["user_states"].([]interface{})) != 0 || states["has_next_page"] != false {
		t.Fatalf("user states beyond the last page = %d %#v", rec.Code, states)
	}
	for _, tc := range []struct {
		center string
		count  int
	}{{first, 0}, {second, 1}} {
		rec := enterpriseActionsRequest(t, s, http.MethodPost, base+"/budgets", map[string]interface{}{
			"budget_amount": 1000, "prevent_further_usage": true, "budget_scope": "multi_user_cost_center",
			"budget_entity_name": tc.center, "budget_type": "BundlePricing", "budget_product_sku": "ai_credits",
			"budget_alerting": map[string]interface{}{"will_alert": false, "alert_recipients": []string{}},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("create multi-user cost-center budget = %d %q", rec.Code, rec.Body)
		}
		id := decodeRecorderObject(t, rec)["budget"].(map[string]interface{})["id"].(string)
		rec = enterpriseActionsRequest(t, s, http.MethodGet, base+"/budgets/"+id+"/user-states", nil)
		if data := decodeRecorderObject(t, rec); rec.Code != http.StatusOK || data["total_count"] != float64(tc.count) {
			t.Errorf("cost center %s user states = %d %#v, want %d members", tc.center, rec.Code, data, tc.count)
		}
	}
}

func TestEnterpriseBudgetPaginationHonorsDocumentedPageSize(t *testing.T) {
	s := newTestServer()
	s.registerGHEnterpriseBillingRoutes()
	for i := range 105 {
		id := fmt.Sprintf("%03d", i)
		s.store.EnterpriseSettings.EnterpriseBudgets[id] = &store.OrgBudget{ID: id}
	}
	base := "/api/v3/enterprises/bleephub/settings/billing/budgets"
	for _, tc := range []struct {
		query string
		count int
		more  bool
	}{
		{"", 10, true},
		{"?per_page=40", 40, true},
		{"?per_page=1000", 100, true},
		{"?per_page=100&page=2", 5, false},
	} {
		rec := enterpriseActionsRequest(t, s, http.MethodGet, base+tc.query, nil)
		data := decodeRecorderObject(t, rec)
		if rec.Code != http.StatusOK || len(data["budgets"].([]interface{})) != tc.count || data["has_next_page"] != tc.more {
			t.Errorf("budgets%s = %d, count %d, next %v", tc.query, rec.Code, len(data["budgets"].([]interface{})), data["has_next_page"])
		}
	}
}

func TestEnterpriseBillingUsageAndReportExportJourney(t *testing.T) {
	s := newTestServer()
	s.registerGHEnterpriseBillingRoutes()
	s.replaceClockNow(func() time.Time {
		return time.Date(2026, time.March, 20, 12, 0, 0, 0, time.UTC)
	})
	admin := s.store.LookupUserByLogin("admin")
	org := s.store.CreateOrg(admin, "enterprise-usage-org", "Enterprise Usage", "")
	repo := s.store.CreateOrgRepo(org, admin, "api", "", false)
	if repo == nil {
		t.Fatal("seed usage repo")
	}
	started := time.Date(2026, time.March, 10, 12, 0, 0, 0, time.UTC)
	s.store.Mu.Lock()
	s.store.Workflows["enterprise-usage-run"] = &store.Workflow{
		ID: "enterprise-usage-run", RepoFullName: repo.FullName, Status: store.WorkflowStatusCompleted,
		Jobs: map[string]*store.WorkflowJob{
			"test": {JobID: "enterprise-usage-job", StartedAt: started, CompletedAt: started.Add(70 * time.Second)},
		},
	}
	s.store.Mu.Unlock()
	base := "/api/v3/enterprises/bleephub/settings/billing"

	// Unallocated usage is the default detailed report.
	rec := enterpriseActionsRequest(t, s, http.MethodGet, base+"/usage?year=2026&month=3", nil)
	items := decodeRecorderObject(t, rec)["usageItems"].([]interface{})
	if rec.Code != http.StatusOK || len(items) != 1 ||
		items[0].(map[string]interface{})["repositoryName"] != repo.FullName {
		t.Fatalf("enterprise usage = %d %q", rec.Code, rec.Body.String())
	}
	rec = enterpriseActionsRequest(t, s, http.MethodGet, base+"/usage/summary?year=2026&month=3", nil)
	summary := decodeRecorderObject(t, rec)
	if rec.Code != http.StatusOK ||
		summary["usageItems"].([]interface{})[0].(map[string]interface{})["grossQuantity"] != float64(2) {
		t.Fatalf("enterprise summary = %d %#v", rec.Code, summary)
	}

	rec = enterpriseActionsRequest(t, s, http.MethodPost, base+"/reports", map[string]interface{}{
		"report_type": "detailed", "start_date": "2026-03-01", "end_date": "2026-03-20",
	})
	report := decodeRecorderObject(t, rec)
	if rec.Code != http.StatusAccepted || report["status"] != "processing" {
		t.Fatalf("create report = %d %#v", rec.Code, report)
	}
	reportID := report["id"].(string)
	rec = enterpriseActionsRequest(t, s, http.MethodGet, base+"/reports/"+reportID, nil)
	report = decodeRecorderObject(t, rec)
	if rec.Code != http.StatusOK || report["status"] != "completed" ||
		len(report["download_urls"].([]interface{})) != 1 {
		t.Fatalf("complete report = %d %#v", rec.Code, report)
	}
	download := httptest.NewRequest(http.MethodGet,
		"/enterprises/bleephub/billing/reports/"+reportID+"/download", nil)
	rec = httptest.NewRecorder()
	s.requestHandler().ServeHTTP(rec, download)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/csv; charset=utf-8" ||
		!strings.Contains(rec.Body.String(), repo.FullName) {
		t.Fatalf("download report = %d %q", rec.Code, rec.Body.String())
	}
	rec = enterpriseActionsRequest(t, s, http.MethodGet, base+"/reports", nil)
	if exports := decodeRecorderObject(t, rec)["usage_report_exports"].([]interface{}); len(exports) != 1 {
		t.Fatalf("list reports = %d %q", rec.Code, rec.Body.String())
	}

	rec = enterpriseActionsRequest(t, s, http.MethodGet, base+"/advanced-security", nil)
	advanced := decodeRecorderObject(t, rec)
	if rec.Code != http.StatusOK || advanced["repositories"] == nil {
		t.Fatalf("advanced security billing = %d %#v", rec.Code, advanced)
	}
	for _, suffix := range []string{"/premium_request/usage", "/ai_credit/usage"} {
		rec = enterpriseActionsRequest(t, s, http.MethodGet, base+suffix+"?year=2026&month=3", nil)
		if usage := decodeRecorderObject(t, rec); rec.Code != http.StatusOK ||
			len(usage["usageItems"].([]interface{})) != 0 {
			t.Fatalf("%s = %d %#v", suffix, rec.Code, usage)
		}
	}
}

func TestEnterpriseBillingValidationAndAuthorization(t *testing.T) {
	s := newTestServer()
	s.registerGHEnterpriseBillingRoutes()
	base := "/api/v3/enterprises/bleephub/settings/billing"
	rec := enterpriseActionsRequest(t, s, http.MethodPost, base+"/budgets",
		map[string]interface{}{"budget_amount": 1})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("partial budget = %d %q", rec.Code, rec.Body.String())
	}
	rec = enterpriseActionsRequest(t, s, http.MethodPost, base+"/cost-centers",
		map[string]interface{}{"name": ""})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty cost center name = %d", rec.Code)
	}
	rec = enterpriseActionsRequest(t, s, http.MethodPost, base+"/reports",
		map[string]interface{}{"report_type": "detailed", "start_date": "2026-01-01", "end_date": "2026-03-01"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("overlong detailed export = %d", rec.Code)
	}
	member := seedTestUser(s, "enterprise-billing-member")
	s.store.Mu.Lock()
	s.store.Tokens["enterprise-billing-member-token"] = &store.Token{
		Value: "enterprise-billing-member-token", UserID: member.ID,
	}
	s.store.Mu.Unlock()
	rec = enterpriseBearerRequest(t, s, http.MethodGet, base+"/budgets", nil, "enterprise-billing-member-token")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member budgets = %d", rec.Code)
	}
}
