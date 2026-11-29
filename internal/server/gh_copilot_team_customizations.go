package bleephub

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) registerCopilotTeamCustomizationRoutes() {
	const path = "/api/v3/orgs/{org}/teams/{team_slug}/copilot/customizations"
	s.route("GET "+path, s.handleCopilotTeamCustomization)
	s.route("PUT "+path, s.handleCopilotTeamCustomization)
	s.route("DELETE "+path, s.handleCopilotTeamCustomization)
}

func (s *Server) handleCopilotTeamCustomization(w http.ResponseWriter, r *http.Request) {
	login, slug := r.PathValue("org"), r.PathValue("team_slug")
	team := s.store.GetTeam(login, slug)
	if team == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	ctx := r.Context()
	viewer := ghUserFromContext(ctx)
	if viewer == nil && ghInstallationTokenFromContext(ctx) == nil && ghJobTokenFromContext(ctx) == nil {
		writeGHError(w, http.StatusUnauthorized, "Requires authentication")
		return
	}
	if viewer == nil || ghInstallationTokenFromContext(ctx) != nil || ghJobTokenFromContext(ctx) != nil {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	level := store.PermWrite
	if r.Method == http.MethodGet {
		level = store.PermRead
	}
	if scopes, classic := classicOAuthScopesOffered(ctx); classic &&
		!classicScopeCovers(scopes, store.ScopeOrgCopilotAgentSettings, level) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	if token := ghUserToServerTokenFromContext(ctx); token != nil && token.AppID != 0 &&
		!s.userToServerReachesAccount(token, store.OrganizationAccount, login, store.ScopeOrgCopilotAgentSettings, level) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	role, _ := s.store.GetTeamMembership(login, slug, viewer.ID)
	if !s.viewerCanAdminOrg(ctx, login) && role != store.TeamRoleMaintainer {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if team.CopilotCustomization == nil {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		writeJSON(w, http.StatusOK, json.RawMessage(team.CopilotCustomization))
	case http.MethodPut:
		var doc map[string]json.RawMessage
		if !decodeJSONBody(w, r, &doc) || !validateCopilotTeamCustomization(w, doc) {
			return
		}
		data, err := json.Marshal(doc)
		if err != nil {
			writeGHError(w, http.StatusBadRequest, "Invalid customization document")
			return
		}
		if !s.store.UpdateTeam(login, slug, func(current *store.Team) { current.CopilotCustomization = data }) {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		writeJSON(w, http.StatusOK, doc)
	case http.MethodDelete:
		if !s.store.UpdateTeam(login, slug, func(current *store.Team) { current.CopilotCustomization = nil }) {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func validateCopilotTeamCustomization(w http.ResponseWriter, doc map[string]json.RawMessage) bool {
	fail := func(field string) bool {
		writeGHValidationErrorSimple(w, field+" is invalid")
		return false
	}
	if doc == nil {
		return fail("document")
	}
	for name, value := range doc {
		switch name {
		case "pluginAssignments":
			var plugins map[string]struct {
				State string `json:"state"`
			}
			if json.Unmarshal(value, &plugins) != nil || plugins == nil {
				return fail(name)
			}
			for key, plugin := range plugins {
				pluginName, marketplace, ok := strings.Cut(key, "@")
				if !ok || pluginName == "" || marketplace == "" || plugin.State != "defaultEnabled" {
					return fail(name)
				}
			}
		case "extraKnownMarketplaces":
			var marketplaces map[string]map[string]interface{}
			if json.Unmarshal(value, &marketplaces) != nil || marketplaces == nil {
				return fail(name)
			}
			for key, marketplace := range marketplaces {
				if key == "" || marketplace == nil {
					return fail(name)
				}
			}
		default:
			return fail(name)
		}
	}
	return true
}
