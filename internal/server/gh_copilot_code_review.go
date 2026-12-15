package bleephub

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) registerCopilotCodeReviewRoutes() {
	const org = "/api/v3/orgs/{org}/copilot/"
	const repo = "/api/v3/repos/{owner}/{repo}/copilot/code-review/settings"
	const enterprise = "/api/v3/enterprises/{enterprise}/copilot/policies/code-review"
	s.route("GET "+enterprise, s.requireEnterpriseOwner(s.handleEnterpriseCodeReviewPolicy))
	s.route("PUT "+enterprise, s.requireEnterpriseOwner(s.handleEnterpriseCodeReviewPolicy))
	s.route("GET "+org+"policies/code-review", s.handleOrganizationCodeReviewPolicy)
	s.route("PUT "+org+"policies/code-review", s.handleOrganizationCodeReviewPolicy)
	s.route("GET "+org+"code-review/runner", s.handleOrganizationCodeReviewRunner)
	s.route("PUT "+org+"code-review/runner", s.handleOrganizationCodeReviewRunner)
	s.route("GET "+org+"code-review/settings", s.handleOrganizationCodeReviewSettings)
	s.route("PATCH "+org+"code-review/settings", s.handleOrganizationCodeReviewSettings)
	s.route("GET "+repo, s.requirePerm(store.ScopeAdministration, store.PermRead, s.handleRepositoryCodeReviewSettings))
	s.route("PATCH "+repo, s.requirePerm(store.ScopeAdministration, store.PermWrite, s.handleRepositoryCodeReviewSettings))
	s.route("POST /api/v3/repos/{owner}/{repo}/pulls/{number}/copilot-code-review",
		s.handleRequestCopilotCodeReview)
	s.registerCopilotTeamCustomizationRoutes()
}

func classicCodeReviewAccess(r *http.Request, read, write string, allowBilling bool) bool {
	ctx := r.Context()
	if ghInstallationTokenFromContext(ctx) != nil || ghJobTokenFromContext(ctx) != nil {
		return false
	}
	if token := ghPersonalAccessTokenFromContext(ctx); token != nil && token.FineGrained {
		return false
	}
	if token := ghUserToServerTokenFromContext(ctx); token != nil && token.AppID != 0 {
		return false
	}
	scopes, classic := classicOAuthScopesOffered(ctx)
	if !classic {
		return ghUserFromContext(ctx) != nil
	}
	held := parseClassicScopes(scopes)
	_, writeGranted := held[write]
	_, readGranted := held[read]
	_, billingGranted := held["manage_billing:copilot"]
	return writeGranted || (readGranted && r.Method == http.MethodGet) || (allowBilling && billingGranted)
}

func (s *Server) handleEnterpriseCodeReviewPolicy(w http.ResponseWriter, r *http.Request) {
	if !classicCodeReviewAccess(r, "read:enterprise", "admin:enterprise", false) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"policy_state": nullIfEmpty(s.store.EnterpriseCopilotCodeReviewPolicy()),
		})
		return
	}
	var req struct {
		State string `json:"policy_state"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	switch req.State {
	case "enabled_for_all_organizations", "disabled_for_all_organizations", "configured_by_organization_admins":
		s.store.SetEnterpriseCopilotCodeReviewPolicy(req.State)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeGHValidationErrorSimple(w, "policy_state is invalid")
	}
}

func (s *Server) codeReviewOrg(w http.ResponseWriter, r *http.Request) *store.Org {
	org := s.copilotOrgAdmin(w, r)
	if org != nil && !classicCodeReviewAccess(r, "read:org", "admin:org", true) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return nil
	}
	return org
}

func (s *Server) codeReviewPolicy(org *store.Org) (state, manager string) {
	switch s.store.EnterpriseCopilotCodeReviewPolicy() {
	case "enabled_for_all_organizations":
		return "enabled", "enterprise"
	case "disabled_for_all_organizations":
		return "disabled", "enterprise"
	}
	if org.CopilotReview.Policy == "enabled" {
		return "enabled", "organization"
	}
	return "disabled", "organization"
}

func (s *Server) handleOrganizationCodeReviewPolicy(w http.ResponseWriter, r *http.Request) {
	org := s.codeReviewOrg(w, r)
	if org == nil {
		return
	}
	state, manager := s.codeReviewPolicy(org)
	policy := map[string]interface{}{
		"configured_state": nullIfEmpty(org.CopilotReview.Policy), "effective_state": state,
		"editable": manager == "organization", "managed_by": manager,
	}
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, policy)
		return
	}
	if manager == "enterprise" {
		writeJSON(w, http.StatusConflict, map[string]interface{}{
			"message": "The enterprise controls this policy", "code": "POLICY_MANAGED_BY_ENTERPRISE", "policy": policy,
		})
		return
	}
	var req struct {
		State string `json:"state"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.State != "enabled" && req.State != "disabled" {
		writeGHValidationErrorSimple(w, "state is invalid")
		return
	}
	if !s.store.UpdateOrg(org.Login, func(current *store.Org) { current.CopilotReview.Policy = req.State }) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func codeReviewRunnerJSON(runner store.CopilotCodeReviewRunner) map[string]interface{} {
	configuredBy := "code_review"
	if runner.Type == "" {
		runner.Type = "standard"
		configuredBy = "coding_agent"
	}
	return map[string]interface{}{
		"runner_type": runner.Type, "runner_labels": append([]string{}, runner.Labels...),
		"runner_group_name": nullIfEmpty(runner.Group), "configured_by": configuredBy,
		"allow_repository_customization": runner.AllowRepositoryCustomization,
	}
}

func (s *Server) handleOrganizationCodeReviewRunner(w http.ResponseWriter, r *http.Request) {
	org := s.codeReviewOrg(w, r)
	if org == nil {
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, codeReviewRunnerJSON(org.CopilotReview.Runner))
		return
	}
	var req struct {
		Type      string   `json:"runner_type"`
		Labels    []string `json:"runner_labels"`
		Group     string   `json:"runner_group_name"`
		Customize *bool    `json:"allow_repository_customization"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	req.Group = strings.TrimSpace(req.Group)
	for i, label := range req.Labels {
		req.Labels[i] = strings.TrimSpace(label)
		if req.Labels[i] == "" {
			writeGHValidationErrorSimple(w, "runner_labels must not contain an empty label")
			return
		}
	}
	hasSelector := req.Group != "" || len(req.Labels) != 0
	if !(req.Type == "labeled" && hasSelector || req.Type == "standard" && !hasSelector) {
		writeGHValidationErrorSimple(w, "a labeled runner needs labels or a group and a standard runner accepts neither")
		return
	}
	var updated store.CopilotCodeReviewRunner
	if !s.store.UpdateOrg(org.Login, func(current *store.Org) {
		updated = current.CopilotReview.Runner
		updated.Type, updated.Labels, updated.Group = req.Type, req.Labels, req.Group
		if req.Customize != nil {
			updated.AllowRepositoryCustomization = *req.Customize
		}
		current.CopilotReview.Runner = updated
	}) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, codeReviewRunnerJSON(updated))
}

var codeReviewEfforts = []string{"adaptive", "balanced", "lite", "max"}

func codeReviewEffort(configured, inherited string) string {
	if slices.Contains(codeReviewEfforts, configured) {
		return configured
	}
	return inherited
}

func validCodeReviewEffort(w http.ResponseWriter, effort *string, field string) bool {
	if effort == nil || *effort == "inherit" || slices.Contains(codeReviewEfforts, *effort) {
		return true
	}
	writeGHValidationErrorSimple(w, field+" must be inherit or one of "+strings.Join(codeReviewEfforts, ", "))
	return false
}

func (s *Server) handleOrganizationCodeReviewSettings(w http.ResponseWriter, r *http.Request) {
	org := s.codeReviewOrg(w, r)
	if org == nil {
		return
	}
	configured := org.CopilotReview.Effort
	_, manager := s.codeReviewPolicy(org)
	if r.Method == http.MethodPatch {
		if manager == "enterprise" {
			writeJSON(w, http.StatusConflict, map[string]interface{}{
				"message": "The enterprise controls this setting", "code": "SETTING_NOT_EDITABLE",
				"settings": organizationCodeReviewSettingsJSON(configured, manager),
			})
			return
		}
		var req struct {
			Effort *string `json:"default_review_effort"`
		}
		if !decodeJSONBody(w, r, &req) || !validCodeReviewEffort(w, req.Effort, "default_review_effort") {
			return
		}
		if req.Effort != nil {
			configured = codeReviewEffort(*req.Effort, "")
			if !s.store.UpdateOrg(org.Login, func(current *store.Org) { current.CopilotReview.Effort = configured }) {
				writeGHError(w, http.StatusNotFound, "Not Found")
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, organizationCodeReviewSettingsJSON(configured, manager))
}

func organizationCodeReviewSettingsJSON(configured, manager string) map[string]interface{} {
	return map[string]interface{}{
		"default_review_effort": map[string]interface{}{
			"configured": nullIfEmpty(configured), "effective": codeReviewEffort(configured, "balanced"),
			"github_default": "balanced", "editable": manager == "organization", "managed_by": manager,
		},
		"available_review_efforts": codeReviewEfforts,
	}
}

func (s *Server) handleRepositoryCodeReviewSettings(w http.ResponseWriter, r *http.Request) {
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return
	}
	if !s.principalHoldsRepoCapability(r.Context(), repo, store.PermAdmin) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	settings := repo.CopilotReview
	if r.Method == http.MethodPatch {
		var req struct {
			Effort       *string `json:"review_effort"`
			Severity     *string `json:"severity_filter"`
			Instructions *bool   `json:"custom_instructions_enabled"`
			MCP          *bool   `json:"mcp_enabled"`
			CrossRepo    *bool   `json:"cross_repo_context_enabled"`
		}
		if !decodeJSONBody(w, r, &req) || !validCodeReviewEffort(w, req.Effort, "review_effort") {
			return
		}
		if req.Severity != nil && !slices.Contains([]string{"no_filter", "low", "low_and_medium"}, *req.Severity) {
			writeGHValidationErrorSimple(w, "severity_filter is invalid")
			return
		}
		if !s.store.UpdateRepo(r.PathValue("owner"), r.PathValue("repo"), func(current *store.Repo) {
			settings = current.CopilotReview
			if req.Effort != nil {
				settings.Effort = codeReviewEffort(*req.Effort, "")
			}
			if req.Severity != nil {
				settings.SeverityFilter = *req.Severity
			}
			if req.Instructions != nil {
				settings.CustomInstructions = req.Instructions
			}
			if req.MCP != nil {
				settings.MCPEnabled = *req.MCP
			}
			if req.CrossRepo != nil {
				settings.CrossRepoContextEnabled = *req.CrossRepo
			}
			current.CopilotReview = settings
		}) {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
	}
	inherited := "balanced"
	if repo.OwnerType == "Organization" {
		if org := s.store.GetOrgByID(repo.OwnerID); org != nil {
			inherited = codeReviewEffort(org.CopilotReview.Effort, inherited)
		}
	}
	severity := settings.SeverityFilter
	if severity == "" {
		severity = "no_filter"
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"review_effort": map[string]interface{}{
			"configured": nullIfEmpty(settings.Effort), "effective": codeReviewEffort(settings.Effort, inherited),
		},
		"available_review_efforts": codeReviewEfforts, "severity_filter": severity,
		"custom_instructions_enabled": settings.CustomInstructions == nil || *settings.CustomInstructions,
		"mcp_enabled":                 settings.MCPEnabled, "cross_repo_context_enabled": settings.CrossRepoContextEnabled,
	})
}

func (s *Server) handleRequestCopilotCodeReview(w http.ResponseWriter, r *http.Request) {
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return
	}
	viewer := ghUserFromContext(r.Context())
	if viewer == nil {
		writeGHError(w, http.StatusUnauthorized, "Requires authentication")
		return
	}
	if !s.viewerHasRepoPermission(r.Context(), repo, store.ScopePullRequests, store.PermWrite) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	number, _ := strconv.Atoi(r.PathValue("number"))
	pr := s.store.GetPullRequestByNumber(repo.ID, number)
	if pr == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	var req struct {
		Effort string `json:"review_effort"`
	}
	if !decodeJSONBodyOptional(w, r, &req) {
		return
	}
	reject := func(status int, reason, message string) {
		writeJSON(w, status, map[string]string{
			"message": message, "failure_reason": reason, "documentation_url": "https://docs.github.com/rest/copilot/copilot-code-review",
		})
	}
	if req.Effort != "" && !slices.Contains(codeReviewEfforts, req.Effort) {
		reject(http.StatusUnprocessableEntity, "INVALID_REVIEW_EFFORT", "The requested review effort is unavailable")
		return
	}
	var org *store.Org
	if repo.OwnerType == "Organization" {
		org = s.store.GetOrgByID(repo.OwnerID)
	}
	if org == nil {
		reject(http.StatusUnprocessableEntity, "LICENSED_ORGANIZATION_UNAVAILABLE", "The repository has no Copilot licensing organization")
		return
	}
	state, _ := s.codeReviewPolicy(org)
	if state != "enabled" {
		reject(http.StatusUnprocessableEntity, "REPOSITORY_INELIGIBLE", "The repository does not permit Copilot code review")
		return
	}
	if s.store.GetCopilotSeat(org.Login, viewer.ID) == nil {
		reject(http.StatusUnprocessableEntity, "ACTOR_INELIGIBLE", "Copilot code review is unavailable to this actor")
		return
	}
	effort := codeReviewEffort(req.Effort, codeReviewEffort(repo.CopilotReview.Effort, codeReviewEffort(org.CopilotReview.Effort, "balanced")))
	request, pending := s.store.QueueCopilotCodeReview(pr.ID, viewer.ID, effort)
	if pending {
		reject(http.StatusConflict, "REQUEST_CONFLICT", "A Copilot code review is already pending")
		return
	}
	if request.NodeID == "" {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"node_id": request.NodeID, "state": request.State})
}
