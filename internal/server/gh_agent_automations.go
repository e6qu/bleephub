package bleephub

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) registerAgentAutomationRoutes() {
	s.registerAgentAutomationTagRoutes()
	const base = "/api/v3/agents/repos/{owner}/{repo}/automations"
	const item = base + "/{automation_id}"
	s.route("GET /api/v3/agents/automations", s.handleListAutomations)
	s.route("GET "+base, s.handleListAutomations)
	s.route("POST "+base, s.handleCreateAutomation)
	s.route("GET "+base+"/available-tools", s.handleAutomationTools)
	s.route("GET "+base+"/available-triggers", s.handleAutomationTriggers)
	s.route("GET "+item, s.handleGetAutomation)
	s.route("PATCH "+item, s.handleUpdateAutomation)
	s.route("DELETE "+item, s.handleDeleteAutomation)
	s.route("GET "+item+"/revisions", s.handleListAutomationRevisions)
	s.route("GET "+item+"/revisions/{revision_id}", s.handleGetAutomationRevision)
	s.route("GET "+item+"/tasks", s.handleListAutomationTasks)
	s.route("POST "+item+"/tasks", s.handleQueueAutomation)
}

func (s *Server) automationViewer(w http.ResponseWriter, r *http.Request) *store.User {
	viewer := ghUserFromContext(r.Context())
	if viewer == nil {
		writeGHError(w, http.StatusUnauthorized, "Requires authentication")
	}
	return viewer
}

func (s *Server) automationResource(w http.ResponseWriter, r *http.Request, write bool) (*store.Repo, *store.AgentAutomation, *store.User) {
	viewer := s.automationViewer(w, r)
	if viewer == nil {
		return nil, nil, nil
	}
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return nil, nil, nil
	}
	id := r.PathValue("automation_id")
	var a *store.AgentAutomation
	if id != "" {
		a = s.store.AgentAutomation(repo.ID, id)
		if a == nil || a.Type == "personal" && a.CreatorID != viewer.ID {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return nil, nil, nil
		}
	}
	if write && (repo.Archived || !s.viewerCanPushRepo(r.Context(), repo)) {
		writeGHError(w, http.StatusForbidden, "Must have write access to the repository")
		return nil, nil, nil
	}
	return repo, a, viewer
}

func automationJSON(a *store.AgentAutomation, config store.AgentAutomationConfig, updated time.Time, summary bool) map[string]interface{} {
	out := map[string]interface{}{
		"id": a.ID, "name": config.Name, "type": config.Type, "enabled": config.Enabled,
		"require_actor_write_permission": config.RequireActorWrite,
		"created_at":                     a.CreatedAt.Format(time.RFC3339), "updated_at": updated.Format(time.RFC3339),
		"created_by": map[string]int{"id": a.CreatorID},
	}
	if !summary {
		out["prompt"] = config.Prompt
		out["continuous_history"] = config.ContinuousHistory
	}
	if len(config.Tools) > 0 {
		out["tools"] = config.Tools
	}
	if len(config.Triggers) > 0 {
		out["triggers"] = config.Triggers
	}
	if config.Model != "" {
		out["model"] = config.Model
	}
	if config.ReasoningEffort != "" {
		out["reasoning_effort"] = config.ReasoningEffort
	}
	return out
}

func (s *Server) currentAutomationJSON(a *store.AgentAutomation, viewerID int, summary bool) map[string]interface{} {
	out := automationJSON(a, a.AgentAutomationConfig, a.UpdatedAt, summary)
	membership := s.store.AgentAutomationTagMembership(a, viewerID)
	out["tag_ids"] = membership.TagIDs
	out["unavailable_tag_ids"] = membership.UnavailableTagIDs
	out["tag_membership_version"] = membership.Version
	return out
}

func (s *Server) handleListAutomations(w http.ResponseWriter, r *http.Request) {
	viewer := s.automationViewer(w, r)
	if viewer == nil {
		return
	}
	repoID := 0
	query := r.URL.Query()
	tagID := query.Get("tag_id")
	includeTags := tagID != "" || query.Get("is_tag_membership_included") == "true"
	if r.PathValue("repo") != "" {
		repo := s.lookupReadableRepoFromPath(w, r)
		if repo == nil {
			return
		}
		repoID = repo.ID
		if tagID != "" {
			if _, found := s.store.GetAgentAutomationTag(repoID, viewer.ID, tagID); !found {
				writeGHError(w, http.StatusNotFound, "Not Found")
				return
			}
		}
	}
	kind := query.Get("type")
	if kind != "" && kind != "personal" && kind != "shared" {
		writeGHError(w, http.StatusBadRequest, "Unknown automation type")
		return
	}
	out := make([]map[string]interface{}, 0)
	for _, a := range s.store.ListAgentAutomations(repoID) {
		if (kind != "" && kind != a.Type) || (a.Type == "personal" && a.CreatorID != viewer.ID) ||
			(repoID != 0 && tagID != "" && a.TagID != tagID) {
			continue
		}
		repo := s.store.GetRepoByID(a.RepoID)
		if repo == nil || !s.viewerCanReadRepo(r.Context(), repo) {
			continue
		}
		row := automationJSON(a, a.AgentAutomationConfig, a.UpdatedAt, true)
		if repoID != 0 && includeTags {
			row = s.currentAutomationJSON(a, viewer.ID, true)
		}
		if repoID == 0 {
			owner, _, _ := strings.Cut(repo.FullName, "/")
			row["repository"] = map[string]interface{}{"id": repo.ID, "owner": owner, "name": repo.Name}
		}
		out = append(out, row)
	}
	page := paginateAndLink(w, r, out)
	if repoID == 0 {
		writeJSON(w, http.StatusOK, page)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"automations": page, "total_count": len(out)})
}

func (s *Server) handleCreateAutomation(w http.ResponseWriter, r *http.Request) {
	repo, _, viewer := s.automationResource(w, r, true)
	if repo == nil {
		return
	}
	config := store.AgentAutomationConfig{Enabled: true, Type: "personal"}
	if !decodeJSONBody(w, r, &config) || !validateAutomationConfig(w, config) {
		return
	}
	a := s.store.CreateAgentAutomation(repo.ID, viewer.ID, config)
	if a == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusCreated, s.currentAutomationJSON(a, viewer.ID, false))
}

func (s *Server) handleGetAutomation(w http.ResponseWriter, r *http.Request) {
	_, a, viewer := s.automationResource(w, r, false)
	if a != nil {
		out := automationJSON(a, a.AgentAutomationConfig, a.UpdatedAt, false)
		if r.URL.Query().Get("is_tag_membership_included") == "true" {
			out = s.currentAutomationJSON(a, viewer.ID, false)
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func (s *Server) handleUpdateAutomation(w http.ResponseWriter, r *http.Request) {
	repo, a, viewer := s.automationResource(w, r, true)
	if a == nil {
		return
	}
	var patch map[string]json.RawMessage
	if !decodeJSONBody(w, r, &patch) {
		return
	}
	for key, value := range patch {
		switch {
		case string(value) == "null":
			writeAgentValidationError(w, "invalid", key+" cannot be null")
			return
		case key == "type":
			writeAgentValidationError(w, "invalid", "type is immutable")
			return
		}
	}
	if patch == nil {
		writeAgentValidationError(w, "invalid", "An automation configuration object is required")
		return
	}
	data, err := json.Marshal(patch)
	if err != nil {
		writeGHError(w, http.StatusBadRequest, "Invalid automation changes")
		return
	}
	a, found := s.store.UpdateAgentAutomation(repo.ID, viewer.ID, a.ID, func(config *store.AgentAutomationConfig) bool {
		if _, present := patch["triggers"]; present {
			config.Triggers = nil
		}
		if err := json.Unmarshal(data, config); err != nil {
			writeAgentValidationError(w, "invalid", "Invalid automation configuration")
			return false
		}
		return validateAutomationConfig(w, *config)
	})
	if !found {
		writeGHError(w, http.StatusNotFound, "Not Found")
	} else if a != nil {
		writeJSON(w, http.StatusOK, s.currentAutomationJSON(a, viewer.ID, false))
	}
}

func (s *Server) handleDeleteAutomation(w http.ResponseWriter, r *http.Request) {
	repo, a, _ := s.automationResource(w, r, true)
	if a == nil {
		return
	}
	if !s.store.DeleteAgentAutomation(repo.ID, a.ID) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func automationRevisionJSON(a *store.AgentAutomation, revision store.AgentAutomationRevision) map[string]interface{} {
	snapshot := automationJSON(a, revision.Snapshot, revision.ChangedAt, false)
	delete(snapshot, "continuous_history")
	return map[string]interface{}{
		"id": revision.ID, "automation_id": a.ID, "revision_number": revision.Number,
		"change_type": revision.ChangeType, "changed_at": revision.ChangedAt.Format(time.RFC3339),
		"creator": map[string]int{"id": a.CreatorID}, "editor": map[string]int{"id": revision.EditorID},
		"editor_type": "user", "snapshot": snapshot,
	}
}

func (s *Server) handleListAutomationRevisions(w http.ResponseWriter, r *http.Request) {
	_, a, _ := s.automationResource(w, r, false)
	if a == nil {
		return
	}
	out := make([]map[string]interface{}, 0, len(a.Revisions))
	cursor := r.URL.Query().Get("cursor")
	adding := cursor == ""
	for _, revision := range slices.Backward(a.Revisions) {
		if !adding {
			adding = revision.ID == cursor
			continue
		}
		out = append(out, automationRevisionJSON(a, revision))
	}
	if !adding {
		writeGHError(w, http.StatusBadRequest, "Invalid revision cursor")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if limit < 1 {
		limit = 30
	}
	out = out[:min(limit, 100, len(out))]
	writeJSON(w, http.StatusOK, map[string]interface{}{"revisions": out})
}

func (s *Server) handleGetAutomationRevision(w http.ResponseWriter, r *http.Request) {
	_, a, _ := s.automationResource(w, r, false)
	if a == nil {
		return
	}
	id := r.PathValue("revision_id")
	for _, revision := range a.Revisions {
		if revision.ID == id {
			writeJSON(w, http.StatusOK, automationRevisionJSON(a, revision))
			return
		}
	}
	writeGHError(w, http.StatusNotFound, "Not Found")
}

func (s *Server) handleListAutomationTasks(w http.ResponseWriter, r *http.Request) {
	repo, a, _ := s.automationResource(w, r, false)
	if a == nil {
		return
	}
	filter := parseAgentTaskFilter(r)
	filter.RepoID = repo.ID
	tasks := paginateAndLink(w, r, s.store.ListAutomationTasks(a.ID, filter))
	out := make([]map[string]interface{}, 0, len(tasks))
	for _, task := range tasks {
		out = append(out, s.agentTaskJSON(task, s.baseURL(r)))
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"tasks": out})
}

func (s *Server) handleQueueAutomation(w http.ResponseWriter, r *http.Request) {
	repo, a, _ := s.automationResource(w, r, true)
	if a == nil {
		return
	}
	var req struct {
		Event   string `json:"event"`
		Context string `json:"context"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.Event != "manual" || utf8.RuneCountInString(req.Context) > 10_000 {
		writeAgentValidationError(w, "invalid", "event must be manual and context must be at most 10,000 characters")
		return
	}
	task, disabled := s.store.QueueAgentAutomation(repo.ID, a.ID, req.Context)
	if disabled {
		writeGHError(w, http.StatusConflict, "The automation is disabled")
		return
	}
	if task == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"task_id": task.ID, "automation_id": a.ID, "event": req.Event})
}
