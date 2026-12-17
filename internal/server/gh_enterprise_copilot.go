package bleephub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) registerGHEnterpriseCopilotRoutes() {
	const policies = "/api/v3/enterprises/{enterprise}/copilot/policies/"
	const legacy = policies + "coding_agent"
	const cloud = policies + "copilot_in_the_cloud"
	s.route("PUT "+legacy, s.requireEnterpriseOwner(s.setEnterpriseCopilotPolicy(false)))
	s.route("PUT "+cloud, s.requireEnterpriseCloudCopilotWriter(s.setEnterpriseCopilotPolicy(true)))
	for _, method := range []string{"POST ", "DELETE "} {
		s.route(method+legacy+"/organizations", s.requireEnterpriseOwner(s.selectEnterpriseCopilotOrgs(false)))
		s.route(method+cloud+"/organizations", s.requireEnterpriseCloudCopilotWriter(s.selectEnterpriseCopilotOrgs(true)))
	}

	s.route("GET /api/v3/enterprises/{enterprise}/copilot/metrics/reports/enterprise-1-day", s.requireEnterpriseOwner(s.handleEnterpriseCopilotOneDayReport))
	s.route("GET /api/v3/enterprises/{enterprise}/copilot/metrics/reports/enterprise-28-day/latest", s.requireEnterpriseOwner(s.handleEnterpriseCopilotLatest28DayReport))
	s.route("GET /api/v3/enterprises/{enterprise}/copilot/metrics/reports/user-teams-1-day", s.requireEnterpriseOwner(s.handleEnterpriseCopilotOneDayReport))
	s.route("GET /api/v3/enterprises/{enterprise}/copilot/metrics/reports/users-1-day", s.requireEnterpriseOwner(s.handleEnterpriseCopilotOneDayReport))
	s.route("GET /api/v3/enterprises/{enterprise}/copilot/metrics/reports/repos-1-day", s.requireEnterpriseOwner(s.handleEnterpriseCopilotOneDayReport))
	s.route("GET /api/v3/enterprises/{enterprise}/copilot/metrics/reports/users-28-day/latest", s.requireEnterpriseOwner(s.handleEnterpriseCopilotLatest28DayReport))
}

func (s *Server) requireEnterpriseCloudCopilotWriter(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		user, app, userToken := ghUserFromContext(ctx), ghInstallationTokenFromContext(ctx), ghUserToServerTokenFromContext(ctx)
		if user == nil && app == nil && userToken == nil {
			writeGHError(w, http.StatusUnauthorized, "Requires authentication")
			return
		}
		if !s.resolveEnterprise(w, r) {
			return
		}
		const permission = "enterprise_ai_controls"
		if app != nil && app.Permissions[permission] == "write" || userToken != nil && userToken.Permissions[permission] == "write" {
			next(w, r)
			return
		}
		if user != nil && user.SiteAdmin && ghJobTokenFromContext(ctx) == nil {
			if scopes, classic := classicOAuthScopesOffered(ctx); classic {
				held := parseClassicScopes(scopes)
				_, adminScope := held["admin:enterprise"]
				_, copilotScope := held["copilot"]
				if adminScope || copilotScope {
					next(w, r)
					return
				}
			} else if credentialConveysSiteAdmin(ctx) {
				next(w, r)
				return
			}
		}
		writeGHError(w, http.StatusForbidden, "Must be an enterprise owner or have write access to enterprise AI controls.")
	}
}

func decodeEnterpriseCopilotPolicyBody(w http.ResponseWriter, r *http.Request, dest any, strict bool) bool {
	if !strict {
		return decodeJSONBody(w, r, dest)
	}
	var raw json.RawMessage
	if !decodeJSONBody(w, r, &raw) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return jsonDecodeFailed(w, err)
	}
	return true
}

func (s *Server) setEnterpriseCopilotPolicy(strict bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			PolicyState string `json:"policy_state"`
		}
		if !decodeEnterpriseCopilotPolicyBody(w, r, &req, strict) {
			return
		}
		switch req.PolicyState {
		case "enabled_for_all_orgs", "disabled_for_all_orgs", "enabled_for_selected_orgs", "configured_by_org_admins":
			s.store.SetEnterpriseCopilotCodingAgentPolicy(req.PolicyState)
			w.WriteHeader(http.StatusNoContent)
		default:
			writeGHError(w, http.StatusBadRequest, "policy_state must be one of enabled_for_all_orgs, disabled_for_all_orgs, enabled_for_selected_orgs, configured_by_org_admins.")
		}
	}
}

func (s *Server) selectEnterpriseCopilotOrgs(strict bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Organizations    []string                         `json:"organizations"`
			CustomProperties []store.CopilotOrgPropertyFilter `json:"custom_properties"`
		}
		if !decodeEnterpriseCopilotPolicyBody(w, r, &req, strict) {
			return
		}
		if strict {
			if len(req.Organizations)+len(req.CustomProperties) == 0 ||
				(req.Organizations != nil && len(req.Organizations) == 0) ||
				(req.CustomProperties != nil && len(req.CustomProperties) == 0) ||
				len(req.CustomProperties) > 100 || slices.Contains(req.Organizations, "") {
				writeGHValidationErrorSimple(w, "Provide organization logins or up to 100 custom property filters.")
				return
			}
			for _, filter := range req.CustomProperties {
				if filter.PropertyName == "" || len(filter.Values) == 0 || len(filter.Values) > 200 || slices.Contains(filter.Values, "") {
					writeGHValidationErrorSimple(w, "Each custom property filter needs a property name and 1 to 200 values.")
					return
				}
			}
		}
		err := s.store.SelectEnterpriseCopilotOrgs(req.Organizations, req.CustomProperties, r.Method == http.MethodPost, strict)
		switch err {
		case nil:
			w.WriteHeader(http.StatusNoContent)
		case store.ErrCopilotPolicyRequiresSelectedOrgs:
			writeGHError(w, http.StatusBadRequest, err.Error())
		case store.ErrCopilotOrgIneligible:
			writeGHValidationErrorSimple(w, err.Error())
		}
	}
}

// Copilot usage metrics reports. bleephub records no Copilot usage events, so
// every report is empty (the documented shape with no download artifacts)
// rather than fabricated.

func (s *Server) handleEnterpriseCopilotOneDayReport(w http.ResponseWriter, r *http.Request) {
	day := r.URL.Query().Get("day")
	if day == "" {
		store.WriteGHValidationError(w, "CopilotUsageMetricsReport", "day", "missing")
		return
	}
	parsed, err := time.Parse("2006-01-02", day)
	if err != nil {
		store.WriteGHValidationError(w, "CopilotUsageMetricsReport", "day", "invalid")
		return
	}
	// A report can only exist for a day that has already passed.
	if parsed.After(s.currentTime().Truncate(24 * time.Hour)) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"download_links": []string{},
		"report_day":     parsed.Format("2006-01-02"),
	})
}

func (s *Server) handleEnterpriseCopilotLatest28DayReport(w http.ResponseWriter, r *http.Request) {
	// Covers the 28 full days ending yesterday.
	end := s.currentTime().Truncate(24*time.Hour).AddDate(0, 0, -1)
	start := end.AddDate(0, 0, -27)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"download_links":   []string{},
		"report_start_day": start.Format("2006-01-02"),
		"report_end_day":   end.Format("2006-01-02"),
	})
}
