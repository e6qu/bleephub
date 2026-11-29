package bleephub

import (
	"net/http"
	"strings"

	"github.com/e6qu/bleephub/internal/store"
)

type issueCatalogHandler func(http.ResponseWriter, *http.Request, string)

func orgIssueCatalog(next issueCatalogHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r, r.PathValue("org"))
	}
}

func userIssueCatalog(next issueCatalogHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		viewer := ghUserFromContext(ctx)
		if viewer == nil || ghJobTokenFromContext(ctx) != nil {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		var scopes string
		switch {
		case ghPersonalAccessTokenFromContext(ctx) != nil:
			token := ghPersonalAccessTokenFromContext(ctx)
			if token.FineGrained {
				writeGHError(w, http.StatusNotFound, "Not Found")
				return
			}
			scopes = token.Scopes
		case ghUserToServerTokenFromContext(ctx) != nil:
			token := ghUserToServerTokenFromContext(ctx)
			if token.AppID != 0 {
				writeGHError(w, http.StatusNotFound, "Not Found")
				return
			}
			scopes = token.Scopes
		default:
			next(w, r, store.UserIssueCatalogOwner(viewer.ID))
			return
		}
		grants := parseClassicScopes(scopes)
		_, write := grants["user"]
		_, read := grants["read:user"]
		if !write && !(read && r.Method == http.MethodGet) {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		next(w, r, store.UserIssueCatalogOwner(viewer.ID))
	}
}

func issueFieldRestrictedVisibility(owner string) string {
	if strings.HasPrefix(owner, "user:") {
		return "restricted"
	}
	return "organization_members_only"
}

func (s *Server) registerUserIssueCatalogRoutes() {
	s.route("GET /api/v3/user/issue-fields", userIssueCatalog(s.handleListIssueFields))
	s.route("POST /api/v3/user/issue-fields", userIssueCatalog(s.handleCreateIssueField))
	s.route("PATCH /api/v3/user/issue-fields/{issue_field_id}", userIssueCatalog(s.handleUpdateIssueField))
	s.route("DELETE /api/v3/user/issue-fields/{issue_field_id}", userIssueCatalog(s.handleDeleteIssueField))
	s.route("GET /api/v3/user/issue-types", userIssueCatalog(s.handleListIssueTypes))
	s.route("POST /api/v3/user/issue-types", userIssueCatalog(s.handleCreateIssueType))
	s.route("PUT /api/v3/user/issue-types/{issue_type_id}", userIssueCatalog(s.handleUpdateIssueType))
	s.route("DELETE /api/v3/user/issue-types/{issue_type_id}", userIssueCatalog(s.handleDeleteIssueType))
}
