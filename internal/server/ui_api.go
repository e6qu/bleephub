package bleephub

import (
	"errors"
	"net/http"

	"github.com/e6qu/bleephub/internal/store"
)

func (s *Server) registerUIAPIRoutes() {
	s.route("GET /ui-data/repos/{owner}/{repo}/commits", s.enforceIPAllowLists(s.handleUIListCommits))
	s.route("GET /ui-data/repos/{owner}/{repo}/viewer", s.handleUIRepoViewer)
	s.route("GET /ui-data/workflow-runs", s.enforceIPAllowLists(s.handleUIListWorkflowRuns))

	// Browser package adapters kept outside /api/v3 so the REST namespace stays
	// spec-exact.
	s.route("GET /ui-data/repos/{owner}/{repo}/packages", s.handleListRepoPackages)
	// The web Packages tab lists every package type at once; the REST endpoints
	// require a single package_type. These aggregate without one.
	s.route("GET /ui-data/users/{username}/packages", s.handleUIListUserPackages)
	s.route("GET /ui-data/orgs/{org}/packages", s.handleUIListOrgPackages)
	s.route("GET /ui-data/repos/{owner}/{repo}/packages/{package_type}/{package_name}", s.handleGetRepoPackage)
	s.route("DELETE /ui-data/repos/{owner}/{repo}/packages/{package_type}/{package_name}", s.handleDeleteRepoPackage)
	s.route("GET /ui-data/repos/{owner}/{repo}/packages/{package_type}/{package_name}/versions", s.handleListRepoPackageVersions)
	s.route("GET /ui-data/repos/{owner}/{repo}/packages/{package_type}/{package_name}/versions/{package_version_id}", s.handleGetRepoPackageVersion)
	s.route("DELETE /ui-data/repos/{owner}/{repo}/packages/{package_type}/{package_name}/versions/{package_version_id}", s.handleDeleteRepoPackageVersion)
	s.route("GET /ui-data/repos/{owner}/{repo}/packages/{package_type}/{package_name}/versions/{package_version_id}/files", s.handleListRepoPackageFiles)
	s.route("GET /ui-data/repos/{owner}/{repo}/packages/{package_type}/{package_name}/versions/{package_version_id}/files/{file_id}", s.handleDownloadRepoPackageFile)
	s.route("GET /ui-data/users/{username}/packages/{package_type}/{package_name}/versions/{package_version_id}/files", s.handleListUserPackageFiles)
	s.route("GET /ui-data/users/{username}/packages/{package_type}/{package_name}/versions/{package_version_id}/files/{file_id}", s.handleDownloadUserPackageFile)
	s.route("GET /ui-data/orgs/{org}/packages/{package_type}/{package_name}/versions/{package_version_id}/files", s.handleListOrgPackageFiles)
	s.route("GET /ui-data/orgs/{org}/packages/{package_type}/{package_name}/versions/{package_version_id}/files/{file_id}", s.handleDownloadOrgPackageFile)
}

// handleUIRepoViewer gives the browser one successful read for viewer-specific
// repository chrome, avoiding the console errors the public Star/Subscription
// existence checks' expected 404s would log. Mutations still use the REST
// endpoints.
func (s *Server) handleUIRepoViewer(w http.ResponseWriter, r *http.Request) {
	ctx := s.authenticateRequest(r)
	user := ghUserFromContext(ctx)
	if user == nil {
		writeGHError(w, http.StatusUnauthorized, "Requires authentication")
		return
	}
	if suspended, _ := ctx.Value(ctxSuspendedUser).(bool); suspended {
		writeGHError(w, http.StatusForbidden, "This account has been suspended")
		return
	}

	owner := r.PathValue("owner")
	repoName := r.PathValue("repo")
	repo := s.store.GetRepo(owner, repoName)
	if repo == nil || (repo.Private && !s.viewerCanReadRepo(ctx, repo)) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}
	subscription := s.store.GetRepoSubscription(user.ID, repo.ID)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"starred":    s.store.IsRepoStarredBy(user.ID, owner, repoName),
		"subscribed": subscription != nil && subscription.Subscribed,
	})
}

func (s *Server) handleUIListCommits(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if ghUserFromContext(ctx) == nil && ghInstallationTokenFromContext(ctx) == nil && ghUserToServerTokenFromContext(ctx) == nil {
		writeGHError(w, http.StatusUnauthorized, "Requires authentication")
		return
	}

	repo := s.lookupReadableRepoFromPath(w, r)
	if repo == nil {
		return
	}
	if !s.viewerHasRepoPermission(ctx, repo, store.ScopeContents, store.PermRead) {
		writeGHError(w, http.StatusNotFound, "Not Found")
		return
	}

	page := parsePagination(r)
	commits, total, err := s.listRepoCommits(repo, listCommitsOptions{}, page, s.baseURL(r))
	if err != nil {
		switch {
		case errors.Is(err, errRepoGitRepositoryEmpty):
			writeJSON(w, http.StatusOK, []map[string]interface{}{})
		case errors.Is(err, errRepoGitObjectUnavailable):
			writeGHError(w, http.StatusInternalServerError, "Git object unavailable")
		default:
			writeGHError(w, http.StatusInternalServerError, "Git storage unavailable")
		}
		return
	}
	page.writeLink(w, r, total)
	writeJSON(w, http.StatusOK, commits)
}
