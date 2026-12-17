package bleephub

// The code scanning AI Scan setting, at the organization and the repository.
// The two levels and how one bounds the other are described in
// internal/store/code_scanning_ai_scan.go.

import (
	"encoding/json"
	"net/http"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) registerGHCodeScanningAIScanRoutes() {
	s.route("GET /api/v3/repos/{owner}/{repo}/code-scanning/ai-scan",
		s.requirePerm(store.ScopeSecurityEvents, store.PermRead, s.handleGetRepoCodeScanningAIScan))
	s.route("PATCH /api/v3/repos/{owner}/{repo}/code-scanning/ai-scan",
		s.requirePerm(store.ScopeAdministration, store.PermWrite, s.handleUpdateRepoCodeScanningAIScan))
	// The organization setting is for owners and security managers, which no
	// permission scope describes: requirePerm would hold it to administrator
	// standing. The route's own token gate still demands an organization scope
	// of the credential, and the handlers check the standing.
	s.route("GET /api/v3/orgs/{org}/code-scanning/ai-scan", s.orgGated(s.handleGetOrgCodeScanningAIScan))
	s.route("PATCH /api/v3/orgs/{org}/code-scanning/ai-scan", s.orgGated(s.handleUpdateOrgCodeScanningAIScan))
}

func decodeAIScanUpdate(w http.ResponseWriter, r *http.Request, repository bool) (store.RepoAIScanSettings, bool) {
	var patch store.RepoAIScanSettings
	var body map[string]json.RawMessage
	if !decodeJSONBody(w, r, &body) {
		return patch, false
	}
	if len(body) == 0 {
		store.WriteGHValidationError(w, "CodeScanningAIScan", "pr_scan", "missing_field")
		return patch, false
	}
	fields := map[string]*string{"pr_scan": &patch.PullRequest}
	if repository {
		fields["repository_scan"] = &patch.Repository
		fields["scheduled_repository_scan"] = &patch.Scheduled
	}
	for name, raw := range body {
		value := fields[name]
		if value == nil {
			store.WriteGHValidationError(w, "CodeScanningAIScan", "settings", "invalid")
			return patch, false
		}
		if json.Unmarshal(raw, value) != nil ||
			(*value != store.CodeScanningAIScanEnabled && *value != store.CodeScanningAIScanDisabled) {
			store.WriteGHValidationError(w, "CodeScanningAIScan", name, "invalid")
			return patch, false
		}
	}
	return patch, true
}

// viewerManagesOrgSecurity reports whether the caller is an owner of the
// organization or holds its security manager role, the two standings GitHub
// names for this setting.
func (s *Server) viewerManagesOrgSecurity(r *http.Request, orgLogin string) bool {
	if s.viewerCanAdminOrg(r.Context(), orgLogin) {
		return true
	}
	// The role is a person's. An installation or a workflow token acts for an
	// app, not for whoever holds the role, so only a user credential counts.
	user := ghUserFromContext(r.Context())
	if user == nil || ghInstallationTokenFromContext(r.Context()) != nil || ghJobTokenFromContext(r.Context()) != nil {
		return false
	}
	_, manager := s.store.ListUsersWithOrgRole(orgLogin, securityManagerOrgRoleID)[user.ID]
	return manager
}

// requireOrgSecurityManager answers a caller who may not manage the
// organization's security settings, reporting whether it did.
func (s *Server) requireOrgSecurityManager(w http.ResponseWriter, r *http.Request, orgLogin string) bool {
	if ghUserFromContext(r.Context()) == nil && ghInstallationTokenFromContext(r.Context()) == nil {
		writeGHError(w, http.StatusUnauthorized, "Requires authentication")
		return false
	}
	if !s.viewerManagesOrgSecurity(r, orgLogin) {
		writeGHError(w, http.StatusForbidden, "Must be an organization owner or security manager.")
		return false
	}
	return true
}

func (s *Server) handleGetOrgCodeScanningAIScan(w http.ResponseWriter, r *http.Request) {
	org := r.PathValue("org")
	if !s.requireOrgSecurityManager(w, r, org) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"pr_scan": s.store.OrgCodeScanningAIScan(org)})
}

func (s *Server) handleUpdateOrgCodeScanningAIScan(w http.ResponseWriter, r *http.Request) {
	org := r.PathValue("org")
	if !s.requireOrgSecurityManager(w, r, org) {
		return
	}
	patch, ok := decodeAIScanUpdate(w, r, false)
	if !ok {
		return
	}
	if !s.store.UpdateOrg(org, func(o *store.Org) { o.CodeScanningAIScan = patch.PullRequest }) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"pr_scan": s.store.OrgCodeScanningAIScan(org)})
}

func (s *Server) handleGetRepoCodeScanningAIScan(w http.ResponseWriter, r *http.Request) {
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return
	}
	settings, ok := s.store.RepoCodeScanningAIScan(repo.ID)
	if !ok {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *Server) handleUpdateRepoCodeScanningAIScan(w http.ResponseWriter, r *http.Request) {
	repo := s.resolveRepo(w, r)
	if repo == nil {
		return
	}
	patch, ok := decodeAIScanUpdate(w, r, true)
	if !ok {
		return
	}
	settings, err := s.store.UpdateRepoCodeScanningAIScan(repo.ID, patch)
	switch err {
	case nil:
		writeJSON(w, http.StatusOK, settings)
	case store.ErrOrgDisallowsPRAIScan:
		writeGHValidationErrorMessage(w, "CodeScanningAIScan", "pr_scan", "invalid", err.Error())
	case store.ErrScheduledAIScanRequiresRepositoryScan:
		writeGHValidationErrorMessage(w, "CodeScanningAIScan", "scheduled_repository_scan", "invalid", err.Error())
	default:
		writeGHError(w, http.StatusNotFound, "Not Found")
	}
}
