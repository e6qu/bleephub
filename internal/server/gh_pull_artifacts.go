package bleephub

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/e6qu/bleephub/internal/store"
)

var (
	pullArtifactDigits = regexp.MustCompile(`^[0-9]+$`)
	pullArtifactName   = regexp.MustCompile(`^[\pL\pN]\pM*(?:[ ._-]*[\pL\pN]\pM*)*$`)
	pullArtifactCommit = regexp.MustCompile(`^[0-9a-f]{40}(?:[0-9a-f]{24})?$`)
)

func (s *Server) registerPullArtifactRoutes() {
	s.route("GET /api/v3/repos/{owner}/{repo}/pulls/{number}/artifacts", s.handlePullArtifacts)
	s.route("GET /api/v3/repos/{owner}/{repo}/pulls/{number}/artifacts/{identifier}", s.handlePullArtifacts)
	s.route("PUT /api/v3/repos/{owner}/{repo}/pulls/{number}/artifacts/{identifier}", s.handlePullArtifacts)
	s.route("PATCH /api/v3/repos/{owner}/{repo}/pulls/{number}/artifacts/{identifier}", s.handlePullArtifacts)
	s.route("DELETE /api/v3/repos/{owner}/{repo}/pulls/{number}/artifacts/{identifier}", s.handlePullArtifacts)
}

func (s *Server) handlePullArtifacts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor := ghUserFromContext(ctx)
	if actor == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return
	}
	level := store.PermRead
	if r.Method != http.MethodGet {
		level = store.PermWrite
	}
	if !s.viewerHasRepoPermission(ctx, repo, store.ScopePullRequests, level) ||
		!agentRepoClassicScopeAllowed(r, repo) || level == store.PermWrite && repo.Archived {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	number, _ := strconv.Atoi(r.PathValue("number"))
	pr := s.store.GetPullRequestByNumber(repo.ID, number)
	if pr == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	identifier := r.PathValue("identifier")
	if r.Method == http.MethodGet && identifier == "" {
		s.listPullArtifacts(w, r, pr)
		return
	}
	change := store.PullArtifactChange{ActorID: actor.ID}
	if pullArtifactDigits.MatchString(identifier) {
		if r.Method == http.MethodPut {
			writeGHValidationErrorSimple(w, "PUT requires an artifact name")
			return
		}
		change.Number, _ = strconv.Atoi(identifier)
		if change.Number <= 0 {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
	} else {
		if r.Method == http.MethodGet {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		if utf8.RuneCountInString(identifier) > 231 || !pullArtifactName.MatchString(identifier) {
			writeGHValidationErrorSimple(w, "Invalid artifact name")
			return
		}
		change.Name = identifier
	}
	if r.Method == http.MethodGet {
		s.getPullArtifact(w, r, pr, change.Number)
		return
	}
	change.Delete = r.Method == http.MethodDelete
	change.Upsert = r.Method == http.MethodPut
	if !change.Delete && !readPullArtifactChange(w, r, &change) {
		return
	}
	artifact, created, err := s.store.ChangePullArtifact(pr.ID, change)
	switch {
	case errors.Is(err, store.ErrPullArtifactMissing):
		writeGHError(w, http.StatusNotFound, "Not Found")
	case errors.Is(err, store.ErrPullArtifactConflict):
		writeGHError(w, http.StatusConflict, err.Error())
	case change.Delete:
		w.WriteHeader(http.StatusNoContent)
	default:
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeJSON(w, status, s.pullArtifactJSON(artifact, artifact.Versions[len(artifact.Versions)-1], artifact.Versions[0].CreatedAt))
	}
}

func readPullArtifactChange(w http.ResponseWriter, r *http.Request, change *store.PullArtifactChange) bool {
	var input map[string]json.RawMessage
	if !decodeJSONBody(w, r, &input) {
		return false
	}
	change.Kind = "generic"
	for key, raw := range input {
		var value *string
		if json.Unmarshal(raw, &value) != nil || value == nil || *value == "" {
			writeGHValidationErrorSimple(w, "Invalid value for "+key)
			return false
		}
		switch {
		case key == "body":
			change.Body = value
		case key == "commit_oid" && pullArtifactCommit.MatchString(*value):
			change.CommitOID = value
		case key == "type" && change.Upsert && (*value == "generic" || *value == "embedded_html"):
			change.Kind = *value
		default:
			writeGHValidationErrorSimple(w, "Invalid field: "+key)
			return false
		}
	}
	if change.Body == nil && (change.Upsert || change.CommitOID == nil) {
		writeGHValidationErrorSimple(w, "Provide artifact content or, when patching, a commit OID")
		return false
	}
	return true
}

func (s *Server) listPullArtifacts(w http.ResponseWriter, r *http.Request, pr *store.PullRequest) {
	if name := invalidRESTPaginationQuery(r); name != "" {
		writeGHValidationErrorSimple(w, "Invalid "+name)
		return
	}
	commit := r.URL.Query().Get("commit_oid")
	switch {
	case commit == "current" || !r.URL.Query().Has("commit_oid"):
		commit = pullRequestHeadSHA(pr, s.store)
	case commit == "all" || pullArtifactCommit.MatchString(commit):
	default:
		writeGHValidationErrorSimple(w, "Invalid commit_oid")
		return
	}
	out := make([]map[string]interface{}, 0, len(pr.Artifacts))
	for _, a := range pr.Artifacts {
		var unassociated *store.IssueArtifactVersion
		var selected *store.IssueArtifactVersion
		for _, version := range slices.Backward(a.Versions) {
			if commit == "all" || version.CommitOID == commit {
				selected = &version
				break
			}
			if version.CommitOID == "" && unassociated == nil {
				unassociated = &version
			}
		}
		if selected == nil {
			selected = unassociated
		}
		if selected != nil {
			out = append(out, s.pullArtifactJSON(a, *selected, selected.CreatedAt))
		}
	}
	writeJSON(w, http.StatusOK, paginateAndLink(w, r, out))
}

func (s *Server) getPullArtifact(w http.ResponseWriter, r *http.Request, pr *store.PullRequest, number int) {
	if name := invalidRESTPaginationQuery(r); name != "" {
		writeGHValidationErrorSimple(w, "Invalid "+name)
		return
	}
	for _, artifact := range pr.Artifacts {
		if artifact.Number != number {
			continue
		}
		total := len(artifact.Versions)
		start, end := issueArtifactPage(r, total)
		versions := make([]map[string]interface{}, 0, end-start)
		for _, version := range slices.Backward(artifact.Versions[total-end : total-start]) {
			versions = append(versions, map[string]interface{}{
				"version": version.Number, "name": version.Name, "body": version.Body,
				"actor": s.issueArtifactActor(version.ActorID), "commit_oid": nullableString(version.CommitOID),
				"created_at": version.CreatedAt.Format(time.RFC3339),
			})
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"artifact": s.pullArtifactJSON(artifact, artifact.Versions[total-1], artifact.Versions[0].CreatedAt),
			"versions": versions, "has_next_page": end < total,
		})
		return
	}
	writeGHError(w, http.StatusNotFound, "Not Found")
}

func (s *Server) pullArtifactJSON(a store.IssueArtifact, version store.IssueArtifactVersion, created time.Time) map[string]interface{} {
	creator := s.issueArtifactActor(a.CreatorID)
	if creator == nil {
		creator = map[string]interface{}{"id": a.CreatorID, "login": "ghost"}
	}
	return map[string]interface{}{
		"id": a.ID, "number": a.Number, "type": a.Type, "name": version.Name,
		"body": version.Body, "commit_oid": nullableString(version.CommitOID),
		"creator": creator, "updated_by_actor": s.issueArtifactActor(version.ActorID),
		"created_at": created.Format(time.RFC3339), "updated_at": version.CreatedAt.Format(time.RFC3339),
	}
}
