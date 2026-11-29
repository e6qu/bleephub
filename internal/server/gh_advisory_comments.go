package bleephub

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) registerAdvisoryCommentRoutes() {
	const path = "/api/v3/repos/{owner}/{repo}/security-advisories/{ghsa_id}/comments"
	s.route("GET "+path, s.handleListAdvisoryComments)
	s.route("POST "+path, s.handleCreateAdvisoryComment)
	s.route("GET "+path+"/{comment_id}", s.handleGetAdvisoryComment)
	s.route("PATCH "+path+"/{comment_id}", s.handleUpdateAdvisoryComment)
}

type advisoryCommentAccess struct {
	repo         *store.Repo
	advisory     *store.SecurityAdvisory
	viewer       *store.User
	manage       bool
	collaborator bool
	internalRead bool
}

func (s *Server) advisoryCommentAccess(w http.ResponseWriter, r *http.Request) *advisoryCommentAccess {
	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return nil
	}
	advisory := s.store.GetSecurityAdvisoryByGHSA(repo.ID, r.PathValue("ghsa_id"))
	if advisory == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return nil
	}
	ctx := r.Context()
	viewer := ghUserFromContext(ctx)
	level := store.PermRead
	if r.Method != http.MethodGet {
		level = store.PermWrite
	}
	if (repo.Private || !advisoryIsPublic(advisory) || level == store.PermWrite) &&
		!s.credentialGrantsRepo(ctx, repo, store.ScopeRepositoryAdvisories, level) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return nil
	}
	manage := s.principalHoldsRepoCapability(ctx, repo, store.PermAdmin) ||
		s.viewerHasRepoSecurityAccess(r, repo)
	hasInternalGrant := (ghInstallationTokenFromContext(ctx) != nil ||
		ghPersonalAccessTokenFromContext(ctx) != nil && ghPersonalAccessTokenFromContext(ctx).FineGrained ||
		ghUserToServerTokenFromContext(ctx) != nil && ghUserToServerTokenFromContext(ctx).AppID != 0) &&
		s.credentialGrantsRepo(ctx, repo, store.ScopeRepositoryAdvisories, store.PermRead)
	collaborator := manage
	if viewer != nil && !collaborator {
		collaborator = viewer.ID == advisory.AuthorID || slices.ContainsFunc(advisory.CollaboratingUsers,
			func(login string) bool { return strings.EqualFold(login, viewer.Login) })
	}
	if !advisoryIsPublic(advisory) && !collaborator && r.Method != http.MethodGet {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return nil
	}
	return &advisoryCommentAccess{repo: repo, advisory: advisory, viewer: viewer, manage: manage, collaborator: collaborator, internalRead: hasInternalGrant}
}

func (a *advisoryCommentAccess) canRead(c *store.SecurityAdvisoryComment) bool {
	return a.collaborator || a.internalRead || (!c.Internal && advisoryIsPublic(a.advisory))
}

func (a *advisoryCommentAccess) comment(r *http.Request) *store.SecurityAdvisoryComment {
	id, err := strconv.Atoi(r.PathValue("comment_id"))
	if err != nil {
		return nil
	}
	for i := range a.advisory.Comments {
		c := &a.advisory.Comments[i]
		if c.ID == id && a.canRead(c) {
			return c
		}
	}
	return nil
}

func (s *Server) handleListAdvisoryComments(w http.ResponseWriter, r *http.Request) {
	access := s.advisoryCommentAccess(w, r)
	if access == nil {
		return
	}
	out := make([]map[string]interface{}, 0)
	for i := range access.advisory.Comments {
		comment := &access.advisory.Comments[i]
		if access.canRead(comment) {
			out = append(out, s.advisoryCommentJSON(r, access, comment))
		}
	}
	writeJSON(w, http.StatusOK, paginateAndLink(w, r, out))
}

func (s *Server) handleGetAdvisoryComment(w http.ResponseWriter, r *http.Request) {
	access := s.advisoryCommentAccess(w, r)
	if access == nil {
		return
	}
	comment := access.comment(r)
	if comment == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, s.advisoryCommentJSON(r, access, comment))
}

func advisoryCommentBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	var req struct {
		Body string `json:"body"`
	}
	if !decodeJSONBody(w, r, &req) {
		return "", false
	}
	if strings.TrimSpace(req.Body) == "" {
		store.WriteGHValidationError(w, "RepositoryAdvisoryComment", "body", "missing_field")
		return "", false
	}
	return req.Body, true
}

func (s *Server) handleCreateAdvisoryComment(w http.ResponseWriter, r *http.Request) {
	access := s.advisoryCommentAccess(w, r)
	if access == nil {
		return
	}
	if !access.collaborator || access.viewer == nil {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	body, ok := advisoryCommentBody(w, r)
	if !ok {
		return
	}
	comment := s.store.CreateSecurityAdvisoryComment(access.advisory.ID, access.viewer.ID, body)
	if comment == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	response := s.advisoryCommentJSON(r, access, comment)
	writeJSONCreated(w, jsonStringField(response, "url"), response)
}

func (s *Server) handleUpdateAdvisoryComment(w http.ResponseWriter, r *http.Request) {
	access := s.advisoryCommentAccess(w, r)
	if access == nil {
		return
	}
	comment := access.comment(r)
	if comment == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	if !access.manage && (access.viewer == nil || access.viewer.ID != comment.AuthorID) {
		writeGHError(w, http.StatusForbidden, "Forbidden")
		return
	}
	body, ok := advisoryCommentBody(w, r)
	if !ok {
		return
	}
	comment = s.store.UpdateSecurityAdvisoryComment(access.advisory.ID, comment.ID, body)
	if comment == nil {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, s.advisoryCommentJSON(r, access, comment))
}

func (s *Server) advisoryCommentJSON(r *http.Request, access *advisoryCommentAccess, comment *store.SecurityAdvisoryComment) map[string]interface{} {
	base := s.baseURL(r)
	htmlURL := base + "/" + access.repo.FullName + "/security/advisories/" + access.advisory.GHSAID
	advisoryURL := base + "/api/v3/repos/" + access.repo.FullName + "/security-advisories/" + access.advisory.GHSAID
	var author interface{}
	if user := s.store.GetUserByID(comment.AuthorID); user != nil {
		author = store.UserToJSON(user, base)
	}
	id := strconv.Itoa(comment.ID)
	return map[string]interface{}{
		"id": comment.ID, "node_id": comment.NodeID, "body": comment.Body, "user": author,
		"url": advisoryURL + "/comments/" + id, "html_url": htmlURL + "#advisory-comment-" + id,
		"advisory_url": advisoryURL, "author_association": store.AuthorAssociation(s.store, comment.AuthorID, access.repo),
		"created_at": comment.CreatedAt.Format(time.RFC3339), "updated_at": comment.UpdatedAt.Format(time.RFC3339),
	}
}
