package bleephub

import (
	"errors"
	"net/http"
	"strings"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) registerAgentAutomationTagRoutes() {
	const tags = "/api/v3/agents/repos/{owner}/{repo}/automation-tags"
	const tag = tags + "/{tag_id}"
	const membership = "/api/v3/agents/repos/{owner}/{repo}/automations/{automation_id}/tags/{tag_id}"
	s.route("GET "+tags, s.handleListAutomationTags)
	s.route("POST "+tags, s.handleCreateAutomationTag)
	s.route("GET "+tag, s.handleGetAutomationTag)
	s.route("PATCH "+tag, s.handleUpdateAutomationTag)
	s.route("DELETE "+tag, s.handleUpdateAutomationTag)
	s.route("PUT "+membership, s.handleAutomationTagMembership)
	s.route("DELETE "+membership, s.handleAutomationTagMembership)
	s.route("GET /api/v3/agents/repos/{owner}/{repo}/automations/configuration", s.handleAutomationConfiguration)
}

func (s *Server) handleAutomationConfiguration(w http.ResponseWriter, r *http.Request) {
	repo, _, _ := s.automationResource(w, r, false)
	if repo == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{
		"automations_enabled":           !repo.Archived,
		"can_manage_automations":        !repo.Archived && s.viewerCanPushRepo(r.Context(), repo),
		"allow_read_access_triggers":    !repo.Archived,
		"require_trigger_scoped_writes": false,
	})
}

func (s *Server) automationTagResource(w http.ResponseWriter, r *http.Request, write bool) (*store.Repo, *store.User) {
	viewer := s.automationViewer(w, r)
	if viewer == nil {
		return nil, nil
	}
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return nil, nil
	}
	level := store.PermRead
	if write {
		level = store.PermWrite
	}
	if write && repo.Archived || !s.viewerHasRepoPermission(r.Context(), repo, store.ScopeAgentTasks, level) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return nil, nil
	}
	if !agentRepoClassicScopeAllowed(r, repo) {
		denyMissingScope(w, store.ScopeContents)
		return nil, nil
	}
	return repo, viewer
}

func agentRepoClassicScopeAllowed(r *http.Request, repo *store.Repo) bool {
	scopes, classic := classicOAuthScopesOffered(r.Context())
	if !classic {
		return true
	}
	offered := parseClassicScopes(scopes)
	_, private := offered["repo"]
	_, public := offered["public_repo"]
	return private || public && !repo.Private && repo.Visibility != "internal"
}

func (s *Server) handleListAutomationTags(w http.ResponseWriter, r *http.Request) {
	repo, viewer := s.automationTagResource(w, r, false)
	if repo == nil {
		return
	}
	tags := s.store.ListAgentAutomationTags(repo.ID, viewer.ID)
	writeJSON(w, http.StatusOK, map[string]interface{}{"tags": paginateAndLink(w, r, tags), "total_count": len(tags)})
}

func (s *Server) handleCreateAutomationTag(w http.ResponseWriter, r *http.Request) {
	repo, viewer := s.automationTagResource(w, r, true)
	if repo == nil {
		return
	}
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Key         string `json:"idempotency_key"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Name) == "" || req.Key == "" || len(req.Key) > 256 {
		writeGHError(w, http.StatusUnprocessableEntity, "A name and an idempotency key of 1–256 bytes are required")
		return
	}
	tag, err := s.store.CreateAgentAutomationTag(repo.ID, viewer.ID, req.Name, req.Description, req.Key)
	if err != nil {
		writeAutomationTagError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, tag)
}

func (s *Server) handleGetAutomationTag(w http.ResponseWriter, r *http.Request) {
	repo, viewer := s.automationTagResource(w, r, false)
	if repo == nil {
		return
	}
	tag, ok := s.store.GetAgentAutomationTag(repo.ID, viewer.ID, r.PathValue("tag_id"))
	if !ok {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, tag)
}

func (s *Server) handleUpdateAutomationTag(w http.ResponseWriter, r *http.Request) {
	repo, viewer := s.automationTagResource(w, r, true)
	if repo == nil {
		return
	}
	remove := r.Method == http.MethodDelete
	var req struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		Expected    *string `json:"expected_tag_version"`
	}
	if remove {
		if expected := r.URL.Query()["expected_tag_version"]; len(expected) != 0 {
			req.Expected = &expected[0]
		}
	} else if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.Expected == nil || req.Name != nil && strings.TrimSpace(*req.Name) == "" {
		writeGHError(w, http.StatusUnprocessableEntity, "A tag version and valid display fields are required")
		return
	}
	tag, err := s.store.UpdateAgentAutomationTag(repo.ID, viewer.ID, r.PathValue("tag_id"), *req.Expected, req.Name, req.Description, remove)
	if err != nil {
		writeAutomationTagError(w, err)
		return
	}
	if remove {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, tag)
}

func (s *Server) handleAutomationTagMembership(w http.ResponseWriter, r *http.Request) {
	repo, viewer := s.automationTagResource(w, r, true)
	if repo == nil {
		return
	}
	attach := r.Method == http.MethodPut
	var req struct {
		Expected *string `json:"expected_tag_membership_version"`
	}
	if attach {
		if !decodeJSONBody(w, r, &req) {
			return
		}
	} else if expected := r.URL.Query()["expected_tag_membership_version"]; len(expected) != 0 {
		req.Expected = &expected[0]
	}
	if req.Expected == nil {
		writeGHError(w, http.StatusUnprocessableEntity, "A tag membership version is required")
		return
	}
	membership, err := s.store.ChangeAgentAutomationTagMembership(repo.ID, viewer.ID, r.PathValue("automation_id"), r.PathValue("tag_id"), *req.Expected, attach)
	if err != nil {
		writeAutomationTagError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, membership)
}

func writeAutomationTagError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrAutomationTagNotFound) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	code := "automation_tag_version_conflict"
	switch {
	case errors.Is(err, store.ErrAutomationTagScope):
		code = "automation_tag_scope_mismatch"
	case errors.Is(err, store.ErrAutomationTagLimit):
		code = "automation_tag_membership_limit"
	}
	writeJSON(w, http.StatusConflict, map[string]string{"message": err.Error(), "code": code, "documentation_url": "https://docs.github.com/rest/agent-automations"})
}
