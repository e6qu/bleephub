package bleephub

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/e6qu/bleephub/internal/store"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func (s *Server) registerSecretScanningDryRunRoutes() {
	const repo = "/api/v3/repos/{owner}/{repo}/secret-scanning/custom-patterns/dry-runs"
	const org = "/api/v3/orgs/{org}/secret-scanning/custom-patterns/dry-runs"
	const run = "/{dry_run_id}"
	s.route("POST "+repo, s.requirePerm(store.ScopeAdministration, store.PermWrite, s.handleSecretScanningDryRun))
	s.route("GET "+repo+run, s.requirePerm(store.ScopeAdministration, store.PermWrite, s.handleSecretScanningDryRun))
	s.route("DELETE "+repo+run, s.requirePerm(store.ScopeAdministration, store.PermWrite, s.handleSecretScanningDryRun))
	s.route("POST "+org, s.requireOrgAdmin(store.ScopeOrgAdministration, store.PermWrite, s.handleSecretScanningDryRun))
	s.route("GET "+org+run, s.requireOrgAdmin(store.ScopeOrgAdministration, store.PermWrite, s.handleSecretScanningDryRun))
	s.route("DELETE "+org+run, s.requireOrgAdmin(store.ScopeOrgAdministration, store.PermWrite, s.handleSecretScanningDryRun))
}

func (s *Server) handleSecretScanningDryRun(w http.ResponseWriter, r *http.Request) {
	var scope string
	var repos []*store.Repo
	if orgLogin := r.PathValue("org"); orgLogin != "" {
		org := s.store.GetOrg(orgLogin)
		if org == nil {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		scope = customPatternScope("org", org.Login)
		if r.Method == http.MethodPost {
			repos = s.store.ListReposByOwner(org.Login)
		}
	} else {
		repo := s.lookupReadableRepoFromPath(w, r)
		if repo == nil {
			return
		}
		if !s.viewerMayActOnRepo(r.Context(), repo, store.ScopeAdministration, store.PermWrite, store.PermAdmin) {
			writeGHError(w, http.StatusForbidden, "Must have admin rights to Repository.")
			return
		}
		scope = customPatternScope("repo", repo.FullName)
		repos = []*store.Repo{repo}
	}
	if r.Method == http.MethodPost {
		s.createSecretScanningDryRun(w, r, scope, repos)
		return
	}

	id, err := strconv.Atoi(r.PathValue("dry_run_id"))
	if err != nil || id < 1 {
		writeGHError(w, http.StatusUnprocessableEntity, "Invalid dry run ID")
		return
	}
	if r.Method == http.MethodGet {
		run, found := s.store.GetSecretScanningDryRun(scope, id)
		if !found {
			writeGHError(w, http.StatusNotFound, "Not Found")
			return
		}
		writeJSON(w, http.StatusOK, run)
		return
	}
	found, cancelled := s.store.CancelSecretScanningDryRun(scope, id)
	switch {
	case !found:
		writeGHError(w, http.StatusNotFound, "Not Found")
	case !cancelled:
		writeGHError(w, http.StatusConflict, "The dry run has already finished")
	default:
		writeJSON(w, http.StatusAccepted, map[string]interface{}{"dry_run_id": id, "status": "cancelling"})
	}
}

func (s *Server) createSecretScanningDryRun(w http.ResponseWriter, r *http.Request, scope string, repos []*store.Repo) {
	var req struct {
		Patterns        []store.SecretScanningDryRunPattern `json:"patterns"`
		SelectedRepoIDs *[]int                              `json:"selected_repository_ids"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if len(req.Patterns) == 0 || len(req.Patterns) > maxCustomPatternsPerRequest {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Provide between 1 and 100 patterns"})
		return
	}
	if req.SelectedRepoIDs != nil && (r.PathValue("org") == "" || len(*req.SelectedRepoIDs) == 0 || len(*req.SelectedRepoIDs) > 10) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Select between 1 and 10 repositories for an organization dry run"})
		return
	}
	repoIDs := make([]int, 0, len(repos))
	for _, repo := range repos {
		if secretScanningEnabled(repo) && (req.SelectedRepoIDs == nil || slices.Contains(*req.SelectedRepoIDs, repo.ID)) {
			repoIDs = append(repoIDs, repo.ID)
		}
	}
	id, patterns, errors := s.store.CreateSecretScanningDryRun(scope, len(repoIDs), req.Patterns)
	if len(errors) != 0 {
		validation := make(map[string]interface{}, len(errors))
		for i, code := range errors {
			validation[strconv.Itoa(i)] = map[string]interface{}{"errors": []map[string]string{{"code": code}}}
		}
		writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{"message": "Validation Failed", "validation_errors": validation})
		return
	}
	s.goBackground(func() {
		s.scanSecretScanningDryRun(id, scope, repoIDs, patterns)
	})
	writeJSON(w, http.StatusAccepted, map[string]int{"dry_run_id": id})
}

const secretDryRunMatchCap = 10000

type dryRunPattern struct {
	pattern      *regexp.Regexp
	start        *regexp.Regexp
	end          *regexp.Regexp
	mustMatch    []*regexp.Regexp
	mustNotMatch []*regexp.Regexp
}

func compileDryRunPattern(p *store.SecretScanningCustomPattern) (dryRunPattern, error) {
	out := dryRunPattern{}
	var err error
	out.pattern, err = regexp.Compile(p.Pattern)
	if err != nil {
		return out, err
	}
	if p.StartDelimiter != nil {
		out.start, err = regexp.Compile("(?:" + *p.StartDelimiter + ")\\z")
		if err != nil {
			return out, err
		}
	}
	if p.EndDelimiter != nil {
		out.end, err = regexp.Compile("\\A(?:" + *p.EndDelimiter + ")")
		if err != nil {
			return out, err
		}
	}
	compile := func(raw []string) ([]*regexp.Regexp, error) {
		list := make([]*regexp.Regexp, 0, len(raw))
		for _, expression := range raw {
			r, err := regexp.Compile(expression)
			if err != nil {
				return nil, err
			}
			list = append(list, r)
		}
		return list, nil
	}
	out.mustMatch, err = compile(p.MustMatch)
	if err != nil {
		return out, err
	}
	out.mustNotMatch, err = compile(p.MustNotMatch)
	return out, err
}

func (p dryRunPattern) matches(body string, remaining int) int {
	count := 0
	for _, match := range p.pattern.FindAllStringIndex(body, -1) {
		if match[0] == match[1] {
			continue
		}
		if p.start != nil && !p.start.MatchString(body[:match[0]]) || p.end != nil && !p.end.MatchString(body[match[1]:]) {
			continue
		}
		value := body[match[0]:match[1]]
		if slices.ContainsFunc(p.mustMatch, func(r *regexp.Regexp) bool { return !r.MatchString(value) }) ||
			slices.ContainsFunc(p.mustNotMatch, func(r *regexp.Regexp) bool { return r.MatchString(value) }) {
			continue
		}
		count++
		if count == remaining {
			break
		}
	}
	return count
}

func (s *Server) scanSecretScanningDryRun(id int, scope string, repoIDs []int, specs []*store.SecretScanningCustomPattern) {
	if !s.store.StartSecretScanningDryRun(id) {
		return
	}
	counts := make([]int, len(specs))
	status := "failed"
	defer func() { s.store.FinishSecretScanningDryRun(id, status, counts, secretDryRunMatchCap) }()
	patterns := make([]dryRunPattern, 0, len(specs))
	for _, pattern := range specs {
		compiled, err := compileDryRunPattern(pattern)
		if err != nil {
			return
		}
		patterns = append(patterns, compiled)
	}

	org, orgRun := strings.CutPrefix(scope, "org:")
	for _, repoID := range repoIDs {
		if s.lifetime.Err() != nil || !s.store.SecretScanningDryRunActive(id) {
			return
		}
		repo := s.store.GetRepoByID(repoID)
		if !secretScanningEnabled(repo) {
			continue
		}
		owner, _, _ := strings.Cut(repo.FullName, "/")
		if orgRun && (repo.OwnerType != "Organization" || !strings.EqualFold(owner, org)) {
			continue
		}
		if err := s.scanSecretDryRunRepo(s.lifetime, id, repo, patterns, counts); err != nil {
			s.logger.Warn().Int("dry_run_id", id).Int("repository_id", repoID).Msg("secret scanning dry run could not scan repository")
			return
		}
	}
	status = "completed"
}

func (s *Server) scanSecretDryRunRepo(ctx context.Context, id int, repo *store.Repo, patterns []dryRunPattern, counts []int) error {
	owner, _, _ := strings.Cut(repo.FullName, "/")
	stor := s.store.GetGitStorage(owner, repo.Name)
	if stor == nil {
		return fmt.Errorf("git storage unavailable")
	}
	ref, err := stor.Reference(plumbing.NewBranchReferenceName(repo.DefaultBranch))
	if err == plumbing.ErrReferenceNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	commit, err := object.GetCommit(stor, ref.Hash())
	if err != nil {
		return err
	}
	tree, err := commit.Tree()
	if err != nil {
		return err
	}
	files := tree.Files()
	defer files.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !s.store.SecretScanningDryRunActive(id) {
			return nil
		}
		file, err := files.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		body, err := readSecretScanningBlob(&file.Blob)
		if err != nil {
			return err
		}
		for i, pattern := range patterns {
			if remaining := secretDryRunMatchCap - counts[i]; remaining > 0 {
				counts[i] += pattern.matches(body, remaining)
			}
		}
	}
}
