package bleephub

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) registerIssueArtifactRoutes() {
	const list = "/api/v3/repos/{owner}/{repo}/issues/{number}/artifacts"
	const item = list + "/{artifact_number}"
	s.route("GET "+list, s.handleListIssueArtifacts)
	s.route("POST "+list, s.handleCreateIssueArtifact)
	s.route("GET "+item, s.handleGetIssueArtifact)
	s.route("PATCH "+item, s.handleUpdateIssueArtifact)
	s.route("DELETE "+item, s.handleDeleteIssueArtifact)
}

func (s *Server) resolveIssueArtifactParent(w http.ResponseWriter, r *http.Request) (*store.Repo, *store.Issue, bool) {
	repo, issue, ok := s.resolveIssueForFieldValues(w, r)
	if !ok {
		return nil, nil, false
	}
	ctx := r.Context()
	if r.Method == http.MethodGet {
		if !s.viewerHasRepoPermission(ctx, repo, store.ScopeIssues, store.PermRead) {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return nil, nil, false
		}
	} else {
		viewer := ghUserFromContext(ctx)
		author := viewer != nil && viewer.ID == issue.AuthorID
		allowed := s.viewerHasRepoPermission(ctx, repo, store.ScopeIssues, store.PermWrite)
		if repo.Archived || s.store.RepoLockedForMigration(repo.FullName) ||
			(!allowed && (!author || issue.Locked || !s.credentialGrantsRepo(ctx, repo, store.ScopeIssues, store.PermWrite))) {
			writeGHError(w, http.StatusForbidden, "Forbidden")
			return nil, nil, false
		}
	}
	return repo, issue, true
}

func issueArtifactPage(r *http.Request, total int) (int, int) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if perPage < 1 {
		perPage = 30
	}
	perPage = min(perPage, 100)
	if page > total/perPage+1 {
		return total, total
	}
	start := min((max(page, 1)-1)*perPage, total)
	return start, start + min(perPage, total-start)
}

func (s *Server) handleListIssueArtifacts(w http.ResponseWriter, r *http.Request) {
	repo, issue, ok := s.resolveIssueArtifactParent(w, r)
	if !ok {
		return
	}
	kind := r.URL.Query().Get("type")
	artifacts := slices.DeleteFunc(issue.Artifacts, func(a store.IssueArtifact) bool {
		return kind != "" && a.Type != kind
	})
	start, stop := issueArtifactPage(r, len(artifacts))
	out := make([]map[string]interface{}, 0, stop-start)
	for _, artifact := range artifacts[start:stop] {
		out = append(out, s.issueArtifactJSON(r, repo, issue, artifact))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetIssueArtifact(w http.ResponseWriter, r *http.Request) {
	repo, issue, ok := s.resolveIssueArtifactParent(w, r)
	if !ok {
		return
	}
	number, _ := strconv.Atoi(r.PathValue("artifact_number"))
	for _, artifact := range issue.Artifacts {
		if artifact.Number != number {
			continue
		}
		total := len(artifact.Versions)
		start, stop := issueArtifactPage(r, total)
		versions := make([]map[string]interface{}, 0, stop-start)
		for _, version := range slices.Backward(artifact.Versions[total-stop : total-start]) {
			versions = append(versions, map[string]interface{}{
				"version": version.Number, "name": version.Name, "body": version.Body,
				"body_html":  s.issueArtifactHTML(r, repo, artifact.Type, version.Body),
				"created_at": version.CreatedAt.Format(time.RFC3339), "actor": s.issueArtifactActor(version.ActorID),
			})
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"artifact": s.issueArtifactJSON(r, repo, issue, artifact), "versions": versions,
			"total_count": total, "has_next_page": stop < total,
		})
		return
	}
	writeGHError(w, http.StatusNotFound, "Not Found")
}

type issueArtifactRequest struct {
	Type string  `json:"type"`
	Name *string `json:"name"`
	Body *string `json:"body"`
}

func (req issueArtifactRequest) valid(w http.ResponseWriter) bool {
	if (req.Name == nil && req.Body == nil) || req.Name != nil && strings.TrimSpace(*req.Name) == "" ||
		req.Body != nil && strings.TrimSpace(*req.Body) == "" {
		store.WriteGHValidationError(w, "IssueArtifact", "body", "invalid")
		return false
	}
	return true
}

func issueArtifactActorID(r *http.Request) int {
	if viewer := ghUserFromContext(r.Context()); viewer != nil {
		return viewer.ID
	}
	return 0
}

func (s *Server) handleCreateIssueArtifact(w http.ResponseWriter, r *http.Request) {
	repo, issue, ok := s.resolveIssueArtifactParent(w, r)
	if !ok {
		return
	}
	var req issueArtifactRequest
	if !decodeJSONBody(w, r, &req) || !req.valid(w) {
		return
	}
	if req.Name == nil || req.Body == nil {
		store.WriteGHValidationError(w, "IssueArtifact", "name", "missing_field")
		return
	}
	switch req.Type {
	case "":
		req.Type = "generic"
	case "generic", "link", "plan", "embedded_html":
	default:
		store.WriteGHValidationError(w, "IssueArtifact", "type", "invalid")
		return
	}
	artifact := s.store.CreateIssueArtifact(issue.ID, issueArtifactActorID(r), req.Type, *req.Name, *req.Body)
	if artifact == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSONCreated(w, s.baseURL(r)+r.URL.Path+"/"+strconv.Itoa(artifact.Number), s.issueArtifactJSON(r, repo, issue, *artifact))
}

func (s *Server) handleUpdateIssueArtifact(w http.ResponseWriter, r *http.Request) {
	repo, issue, ok := s.resolveIssueArtifactParent(w, r)
	if !ok {
		return
	}
	var req issueArtifactRequest
	if !decodeJSONBody(w, r, &req) || !req.valid(w) {
		return
	}
	number, _ := strconv.Atoi(r.PathValue("artifact_number"))
	var updated store.IssueArtifact
	ok = s.store.ChangeIssueArtifact(issue.ID, number, func(artifact *store.IssueArtifact) bool {
		version := artifact.Versions[len(artifact.Versions)-1]
		version.Number++
		if req.Name != nil {
			version.Name = *req.Name
		}
		if req.Body != nil {
			version.Body = *req.Body
		}
		version.ActorID = issueArtifactActorID(r)
		version.CreatedAt = s.store.CurrentTime()
		artifact.Versions = append(artifact.Versions, version)
		updated = *artifact
		updated.Versions = slices.Clone(artifact.Versions)
		return false
	})
	if !ok {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, s.issueArtifactJSON(r, repo, issue, updated))
}

func (s *Server) handleDeleteIssueArtifact(w http.ResponseWriter, r *http.Request) {
	_, issue, ok := s.resolveIssueArtifactParent(w, r)
	if !ok {
		return
	}
	number, _ := strconv.Atoi(r.PathValue("artifact_number"))
	if !s.store.ChangeIssueArtifact(issue.ID, number, func(*store.IssueArtifact) bool { return true }) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) issueArtifactActor(id int) map[string]interface{} {
	if actor := s.store.GetUserByID(id); actor != nil {
		return map[string]interface{}{"id": actor.ID, "login": actor.Login}
	}
	return nil
}

func (s *Server) issueArtifactHTML(r *http.Request, repo *store.Repo, kind, source string) interface{} {
	if kind == "embedded_html" {
		return markdownSanitizer.Sanitize(source)
	}
	html, err := s.renderMarkdown(source, "gfm", repo.FullName, s.baseURL(r))
	if err != nil {
		return nil
	}
	return html
}

func (s *Server) issueArtifactJSON(r *http.Request, repo *store.Repo, issue *store.Issue, a store.IssueArtifact) map[string]interface{} {
	first := a.Versions[0]
	current := a.Versions[len(a.Versions)-1]
	words := strings.Fields(current.Body)
	summary := strings.Join(words[:min(24, len(words))], " ")
	return map[string]interface{}{
		"id": a.ID, "number": a.Number, "type": a.Type, "name": current.Name,
		"body": current.Body, "body_html": s.issueArtifactHTML(r, repo, a.Type, current.Body),
		"description": summary, "creator": s.issueArtifactActor(a.CreatorID),
		"updated_by_actor": s.issueArtifactActor(current.ActorID), "created_at": first.CreatedAt.Format(time.RFC3339),
		"updated_at": current.CreatedAt.Format(time.RFC3339),
	}
}
