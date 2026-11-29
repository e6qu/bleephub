package bleephub

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/e6qu/bleephub/internal/store"
)

type dependabotRunnerResponse struct {
	Type   string   `json:"runner_type"`
	Labels []string `json:"runner_labels"`
	Group  *string  `json:"runner_group"`
}

func dependabotRunnerJSON(settings store.DependabotRunnerSettings) dependabotRunnerResponse {
	if settings.Label == "" {
		return dependabotRunnerResponse{Type: "standard", Labels: []string{}}
	}
	out := dependabotRunnerResponse{Type: "labeled", Labels: []string{settings.Label}}
	if settings.Group != "" {
		out.Group = &settings.Group
	}
	return out
}

func (s *Server) dependabotRunnerRepo(w http.ResponseWriter, r *http.Request, level store.PermLevel) *store.Repo {
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return nil
	}
	if ghJobTokenFromContext(r.Context()) != nil ||
		!s.viewerMayActOnRepo(r.Context(), repo, store.ScopeAdministration, level, store.PermAdmin) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return nil
	}
	return repo
}

func (s *Server) handleGetDependabotRunnerSettings(w http.ResponseWriter, r *http.Request) {
	repo := s.dependabotRunnerRepo(w, r, store.PermRead)
	if repo == nil {
		return
	}
	settings := repo.DependabotRunner
	if !s.store.CanUseLabeledDependabotRunner(repo) {
		settings = store.DependabotRunnerSettings{}
	}
	writeJSON(w, http.StatusOK, dependabotRunnerJSON(settings))
}

func (s *Server) handlePutDependabotRunnerSettings(w http.ResponseWriter, r *http.Request) {
	repo := s.dependabotRunnerRepo(w, r, store.PermWrite)
	if repo == nil {
		return
	}
	var req struct {
		Type   string          `json:"runner_type"`
		Labels json.RawMessage `json:"runner_labels"`
		Group  json.RawMessage `json:"runner_group"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	settings := store.DependabotRunnerSettings{}
	switch req.Type {
	case "standard":
		if req.Labels != nil || req.Group != nil {
			store.WriteGHValidationError(w, "DependabotRunner", "runner_type", "invalid")
			return
		}
	case "labeled":
		var labels []string
		if json.Unmarshal(req.Labels, &labels) != nil || len(labels) != 1 ||
			strings.TrimSpace(labels[0]) == "" || !s.store.CanUseLabeledDependabotRunner(repo) {
			store.WriteGHValidationError(w, "DependabotRunner", "runner_labels", "invalid")
			return
		}
		var group string
		if req.Group != nil && json.Unmarshal(req.Group, &group) != nil {
			store.WriteGHValidationError(w, "DependabotRunner", "runner_group", "invalid")
			return
		}
		settings.Label = strings.TrimSpace(labels[0])
		settings.Group = strings.TrimSpace(group)
	default:
		store.WriteGHValidationError(w, "DependabotRunner", "runner_type", "invalid")
		return
	}
	if !s.store.UpdateRepo(r.PathValue("owner"), r.PathValue("repo"), func(repo *store.Repo) {
		repo.DependabotRunner = settings
	}) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, dependabotRunnerJSON(settings))
}
