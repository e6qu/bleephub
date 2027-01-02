package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/e6qu/bleephub/gitstore"
	"github.com/e6qu/bleephub/internal/gitbackend"
	"github.com/go-git/go-git/v5/plumbing"
	gitStorage "github.com/go-git/go-git/v5/storage"
)

type Repo struct {
	CopilotReview CopilotRepoReviewSettings `json:"copilot_review,omitzero"`

	ID            int    `json:"id"`
	NodeID        string `json:"node_id"`
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	Description   string `json:"description"`
	Homepage      string `json:"homepage"`
	DefaultBranch string `json:"default_branch"`
	Visibility    string `json:"visibility"`
	Language      string `json:"language"`
	Owner         *User  `json:"-"`
	OwnerID       int    `json:"owner_id"`   // serialized so Owner can be relinked on reload
	OwnerType     string `json:"owner_type"` // "User" or "Organization"
	// CodeScanningAIScan is the repository's own AI Scan choice: "enabled",
	// "disabled", or empty to follow its organization. See
	// (*Store).RepoCodeScanningAIScan for the value in effect.

	DependabotRunner DependabotRunnerSettings `json:"dependabot_runner,omitzero"`

	CodeScanningAIScan           string `json:"code_scanning_ai_scan,omitempty"`
	CodeScanningRepositoryAIScan string `json:"code_scanning_repository_ai_scan,omitempty"`
	CodeScanningScheduledAIScan  string `json:"code_scanning_scheduled_ai_scan,omitempty"`

	Private                   bool       `json:"private"`
	Fork                      bool       `json:"fork"`
	Archived                  bool       `json:"archived"`
	ArchivedAt                *time.Time `json:"archived_at,omitempty"`
	IsTemplate                bool       `json:"is_template"`
	WebCommitSignoffRequired  bool       `json:"web_commit_signoff_required"`
	HasIssues                 bool       `json:"has_issues"`
	HasProjects               bool       `json:"has_projects"`
	HasWiki                   bool       `json:"has_wiki"`
	WikiEditsUnrestricted     bool       `json:"wiki_edits_unrestricted"` // inverse of github's "restrict editing to collaborators", so the zero value is the checked default (see viewerMayEditWiki)
	HasDiscussions            *bool      `json:"has_discussions"`
	HasPullRequests           bool       `json:"has_pull_requests"`
	AllowSquashMerge          bool       `json:"allow_squash_merge"`
	AllowMergeCommit          bool       `json:"allow_merge_commit"`
	AllowRebaseMerge          bool       `json:"allow_rebase_merge"`
	AllowAutoMerge            bool       `json:"allow_auto_merge"`
	AllowUpdateBranch         bool       `json:"allow_update_branch"`
	DeleteBranchOnMerge       bool       `json:"delete_branch_on_merge"`
	UseSquashPRTitleAsDefault bool       `json:"use_squash_pr_title_as_default"`
	SquashMergeCommitTitle    string     `json:"squash_merge_commit_title"`
	SquashMergeCommitMessage  string     `json:"squash_merge_commit_message"`
	MergeCommitTitle          string     `json:"merge_commit_title"`
	MergeCommitMessage        string     `json:"merge_commit_message"`
	PullRequestCreationPolicy string     `json:"pull_request_creation_policy"`
	IssueCreationPolicy       string     `json:"issue_creation_policy"`
	// HasSponsorships shows a sponsor button; nil derives the answer from the owner's Sponsors listing and FUNDING file.
	HasSponsorships *bool `json:"has_sponsorships,omitempty"`
	// DeclinedTopics are topics an admin declined; never re-suggested nor applied.
	DeclinedTopics                           []string          `json:"declined_topics,omitempty"`
	LicenseKey                               string            `json:"license_key"`
	LicenseName                              string            `json:"license_name"`
	LicenseSPDX                              string            `json:"license_spdx"`
	StargazersCount                          int               `json:"stargazers_count"`
	Topics                                   []string          `json:"topics"`
	Stargazers                               map[int]time.Time `json:"stargazers,omitempty"`
	ParentID                                 int               `json:"parent_id"`
	SourceID                                 int               `json:"source_id"`
	TemplateRepoID                           int               `json:"template_repo_id,omitempty"`
	NextIssueNumber                          int               `json:"-"`
	NextMilestoneNumber                      int               `json:"-"`
	AutomatedSecurityFixesEnabled            bool              `json:"automated_security_fixes_enabled"`
	AdvancedSecurityEnabled                  bool              `json:"advanced_security_enabled"`
	SecretScanningEnabled                    bool              `json:"secret_scanning_enabled"`
	SecretScanningPushProtectionEnabled      bool              `json:"secret_scanning_push_protection_enabled"`
	SecretScanningNonProviderPatternsEnabled bool              `json:"secret_scanning_non_provider_patterns_enabled"`
	PrivateVulnerabilityReportingEnabled     bool              `json:"private_vulnerability_reporting_enabled"`
	VulnerabilityAlertsEnabled               bool              `json:"vulnerability_alerts_enabled"`
	InteractionLimit                         string            `json:"interaction_limit"`
	InteractionLimitExpiry                   *time.Time        `json:"interaction_limit_expiry,omitempty"`
	LFSEnabled                               bool              `json:"lfs_enabled,omitempty"`
	CreatedAt                                time.Time         `json:"created_at"`
	UpdatedAt                                time.Time         `json:"updated_at"`
	PushedAt                                 time.Time         `json:"pushed_at"`
}

func (st *Store) CreateRepo(owner *User, name, description string, private bool) *Repo {
	return st.createRepo(owner.Login+"/"+name, name, description, private, owner.ID, "User", owner)
}

// Name reservations use the same folding as live repositories. A rename and a
// concurrent delete can each hold the source name until their cleanup finishes.
func (st *Store) reserveRepoNameLocked(fullName string) {
	st.PendingRepoCreations[FoldName(fullName)]++
}

func (st *Store) releaseRepoNameLocked(fullName string) {
	key := FoldName(fullName)
	if st.PendingRepoCreations[key] <= 1 {
		delete(st.PendingRepoCreations, key)
	} else {
		st.PendingRepoCreations[key]--
	}
}

func (st *Store) repoNameReservedLocked(fullName string) bool {
	return st.PendingRepoCreations[FoldName(fullName)] != 0
}

func (st *Store) beginRepoInitializationLocked(owner, fullName string) {
	if st.repoInitializations == nil {
		st.repoInitializations = make(map[string]int)
	}
	st.repoInitializations[FoldName(owner)]++
	st.reserveRepoNameLocked(fullName)
}

func (st *Store) finishRepoInitializationLocked(owner, fullName string) {
	key := FoldName(owner)
	if st.repoInitializations[key] <= 1 {
		delete(st.repoInitializations, key)
	} else {
		st.repoInitializations[key]--
	}
	st.releaseRepoNameLocked(fullName)
}

func (st *Store) repoOwnerMatchesLocked(login string, ownerID int, ownerType string) bool {
	if st.accountDeletions[FoldName(login)] {
		return false
	}
	if ownerType == "Organization" {
		org := st.Orgs[ownerID]
		return org != nil && org.Login == login
	}
	user := st.Users[ownerID]
	return ownerType == "User" && user != nil && user.Login == login
}

func (st *Store) createRepo(fullName, name, description string, private bool, ownerID int, ownerType string, owner *User) *Repo {
	ownerLogin, _, _ := strings.Cut(fullName, "/")
	release, err := st.BeginRepoOwnerMutation(ownerLogin)
	if err != nil {
		st.Logger.Warn().Err(err).Str("repo", fullName).Msg("reserve repository owner for creation")
		return nil
	}
	defer release()
	st.Mu.Lock()
	if !st.repoOwnerMatchesLocked(ownerLogin, ownerID, ownerType) ||
		st.RepoByNameLocked(fullName) != nil || st.repoNameReservedLocked(fullName) {
		st.Mu.Unlock()
		return nil
	}
	st.beginRepoInitializationLocked(ownerLogin, fullName)
	st.Mu.Unlock()

	// Storage init does filesystem/S3 I/O; run it outside the lock. The
	// pending-name reservation preserves duplicate-create atomicity.
	openStorage := st.RepoStorageOpen
	if openStorage == nil {
		openStorage = gitbackend.OpenOrInitGitStorage
	}
	stor, err := openStorage(context.Background(), fullName)
	if err != nil {
		st.Mu.Lock()
		st.finishRepoInitializationLocked(ownerLogin, fullName)
		st.Mu.Unlock()
		st.Logger.Error().Str("repo", fullName).Err(err).Msg("create repo: open git storage failed")
		return nil
	}

	st.Mu.Lock()
	defer st.Mu.Unlock()
	st.finishRepoInitializationLocked(ownerLogin, fullName)
	if !st.repoOwnerMatchesLocked(ownerLogin, ownerID, ownerType) || st.RepoByNameLocked(fullName) != nil {
		return nil
	}
	return st.createRepoLocked(nil, fullName, name, description, private, ownerID, ownerType, owner, stor)
}

// createRepoLocked creates a repo record around prepared git storage; caller
// holds st.Mu. The repo row and its default discussion categories commit in one
// transaction (STORE-001/002); a non-nil batch stages them into the caller's
// transaction instead (e.g. PublishCodespace commits repo and codespace together).
func (st *Store) createRepoLocked(batch *PersistBatch, fullName, name, description string, private bool, ownerID int, ownerType string, owner *User, stor gitStorage.Storer) *Repo {
	// GitHub rejects a name colliding only by case; the folded index
	// (name_fold.go) relies on canonical names never colliding under folding.
	if st.RepoByNameLocked(fullName) != nil {
		return nil
	}

	now := st.CurrentTime()
	visibility := "public"
	if private {
		visibility = "private"
	}

	repoID := st.ReserveGlobalID("next_repo", &st.NextRepo)
	repo := &Repo{
		ID:              repoID,
		NodeID:          fmt.Sprintf("R_kgDO%08d", repoID),
		Name:            name,
		FullName:        fullName,
		Description:     description,
		DefaultBranch:   "main",
		Visibility:      visibility,
		Owner:           owner,
		OwnerID:         ownerID,
		OwnerType:       ownerType,
		Private:         private,
		HasIssues:       true,
		HasProjects:     true,
		HasWiki:         true,
		HasDiscussions:  BoolPointer(false),
		HasPullRequests: true,
		// LFS is on for every new repo, as on github.com; the per-repo toggle
		// turns it off. A false default would break `git lfs push` until an
		// enterprise-only endpoint was called.
		LFSEnabled: true,
		// GitHub scans a public repository for secrets automatically; a private
		// one only once Secret Protection is enabled for it.
		SecretScanningEnabled:     !private,
		AllowSquashMerge:          true,
		AllowMergeCommit:          true,
		AllowRebaseMerge:          true,
		PullRequestCreationPolicy: "all",
		IssueCreationPolicy:       "all",
		Topics:                    []string{},
		Stargazers:                map[int]time.Time{},
		NextIssueNumber:           1,
		NextMilestoneNumber:       1,
		CreatedAt:                 now,
		UpdatedAt:                 now,
	}
	if stor == nil {
		var err error
		openStorage := st.RepoStorageOpen
		if openStorage == nil {
			openStorage = gitbackend.OpenOrInitGitStorage
		}
		stor, err = openStorage(context.Background(), fullName)
		if err != nil {
			st.Logger.Error().Str("repo", fullName).Err(err).Msg("create repo: open git storage failed")
			return nil
		}
	}

	ownBatch := batch == nil
	if ownBatch {
		batch = NewPersistBatch(st.Persist)
	}
	batch.Put("repos", strconv.Itoa(repo.ID), repo)
	st.Repos[repo.ID] = repo
	st.ReposByName[fullName] = repo
	st.IndexRepoNameLocked(fullName)
	// A live name no longer redirects.
	delete(st.RepoRedirects, FoldName(fullName))
	st.GitStorages[fullName] = stor
	// git.Init leaves HEAD on refs/heads/master; point it at the default branch.
	if err := SetGitHeadBranch(stor, repo.DefaultBranch); err != nil {
		st.Logger.Error().Str("repo", fullName).Err(err).Msg("create repo: could not point git HEAD at the default branch")
	}

	st.ensureDefaultDiscussionCategoriesBatchLocked(batch, repo.ID)
	st.ensureDefaultLabelsBatchLocked(batch, repo.ID)

	if ownBatch {
		if err := batch.Commit(); err != nil {
			panic(&PersistenceFailure{Op: "batch", Bucket: "repos", Key: strconv.Itoa(repo.ID), Err: err})
		}
	}
	return repo
}

func (st *Store) GetRepo(owner, name string) *Repo {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	return cloneRepo(st.RepoByNameLocked(owner + "/" + name))
}

// GetRepoByFullName resolves an "owner/name" key under the read lock. Handlers
// must use this rather than indexing ReposByName directly: an unsynchronized
// read racing a create/rename/delete write is a fatal concurrent map access.
func (st *Store) GetRepoByFullName(fullName string) *Repo {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	return cloneRepo(st.RepoByNameLocked(fullName))
}

func (st *Store) GetRepoByID(id int) *Repo {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	return cloneRepo(st.Repos[id])
}

func (st *Store) UpdateRepo(owner, name string, fn func(*Repo)) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	current := st.RepoByNameLocked(owner + "/" + name)
	if current == nil {
		return false
	}
	st.updateRepoLocked(current, fn)
	return true
}

func (st *Store) updateRepoLocked(current *Repo, fn func(*Repo)) {
	// Write under the canonical key even if the caller used different casing.
	repoKey := current.FullName
	repo := cloneRepo(current)
	fn(repo)
	repo.UpdatedAt = st.CurrentTime()
	batch := NewPersistBatch(st.Persist)
	batch.Put("repos", strconv.Itoa(repo.ID), repo)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "repos", Key: strconv.Itoa(repo.ID), Err: err})
	}
	st.Repos[repo.ID] = repo
	st.ReposByName[repoKey] = repo
}

// ForkRepo forks sourceRepo under owner, copying git storage and recording
// parent/source linkage. Returns nil if the source is gone or the name is taken.
func (st *Store) ForkRepo(owner *User, sourceRepo *Repo, name string) *Repo {
	ownerLogin := owner.Login
	release, err := st.BeginRepoOwnerMutation(ownerLogin)
	if err != nil {
		st.Logger.Warn().Err(err).Str("owner", owner.Login).Msg("reserve repository owner for fork")
		return nil
	}
	defer release()
	st.Mu.Lock()
	fullName := ownerLogin + "/" + name
	if !st.repoOwnerMatchesLocked(ownerLogin, owner.ID, "User") ||
		st.RepoByNameLocked(fullName) != nil || st.repoNameReservedLocked(fullName) {
		st.Mu.Unlock()
		return nil
	}
	srcStor, ok := st.GitStorages[sourceRepo.FullName]
	if !ok {
		st.Mu.Unlock()
		return nil
	}
	liveSource := st.Repos[sourceRepo.ID]
	if liveSource == nil || liveSource.FullName != sourceRepo.FullName {
		st.Mu.Unlock()
		return nil
	}
	source := cloneRepo(liveSource)
	st.beginRepoInitializationLocked(ownerLogin, fullName)
	st.Mu.Unlock()

	// Copying the object graph may hit S3, so run it outside the lock; the
	// target reservation prevents a create/fork race on the same name.
	openStorage := st.RepoStorageOpen
	if openStorage == nil {
		openStorage = gitbackend.OpenOrInitGitStorage
	}
	stor, err := openStorage(context.Background(), fullName)
	if err == nil {
		err = copyGitStorage(srcStor, stor)
	}
	if err != nil {
		st.Mu.Lock()
		st.finishRepoInitializationLocked(ownerLogin, fullName)
		st.Mu.Unlock()
		st.Logger.Error().Str("repo", fullName).Err(err).Msg("fork repo: copy git storage failed")
		return nil
	}

	st.Mu.Lock()
	if !st.repoOwnerMatchesLocked(ownerLogin, owner.ID, "User") ||
		st.Repos[source.ID] != liveSource || st.RepoByNameLocked(fullName) != nil {
		st.Mu.Unlock()
		_ = deleteRepoGitStorage(fullName)
		st.Mu.Lock()
		st.finishRepoInitializationLocked(ownerLogin, fullName)
		st.Mu.Unlock()
		return nil
	}
	defer st.Mu.Unlock()
	st.finishRepoInitializationLocked(ownerLogin, fullName)

	sourceID := source.ID
	if source.SourceID != 0 {
		sourceID = source.SourceID
	}

	now := st.CurrentTime()
	repoID := st.ReserveGlobalID("next_repo", &st.NextRepo)
	repo := &Repo{
		ID:                        repoID,
		NodeID:                    fmt.Sprintf("R_kgDO%08d", repoID),
		Name:                      name,
		FullName:                  fullName,
		Description:               source.Description,
		Homepage:                  source.Homepage,
		DefaultBranch:             source.DefaultBranch,
		Visibility:                source.Visibility,
		Language:                  source.Language,
		Owner:                     owner,
		OwnerID:                   owner.ID,
		OwnerType:                 "User",
		Private:                   source.Private,
		SecretScanningEnabled:     !source.Private,
		Fork:                      true,
		Archived:                  source.Archived,
		ArchivedAt:                cloneTimePtr(source.ArchivedAt),
		ParentID:                  source.ID,
		SourceID:                  sourceID,
		HasIssues:                 source.HasIssues,
		HasProjects:               source.HasProjects,
		HasWiki:                   source.HasWiki,
		WikiEditsUnrestricted:     source.WikiEditsUnrestricted,
		HasDiscussions:            BoolPointer(RepoHasDiscussions(source)),
		HasPullRequests:           source.HasPullRequests,
		AllowSquashMerge:          source.AllowSquashMerge,
		AllowMergeCommit:          source.AllowMergeCommit,
		AllowRebaseMerge:          source.AllowRebaseMerge,
		AllowAutoMerge:            source.AllowAutoMerge,
		AllowUpdateBranch:         source.AllowUpdateBranch,
		DeleteBranchOnMerge:       source.DeleteBranchOnMerge,
		UseSquashPRTitleAsDefault: source.UseSquashPRTitleAsDefault,
		SquashMergeCommitTitle:    source.SquashMergeCommitTitle,
		SquashMergeCommitMessage:  source.SquashMergeCommitMessage,
		MergeCommitTitle:          source.MergeCommitTitle,
		MergeCommitMessage:        source.MergeCommitMessage,
		PullRequestCreationPolicy: source.PullRequestCreationPolicy,
		IssueCreationPolicy:       source.IssueCreationPolicy,
		LicenseKey:                source.LicenseKey,
		LicenseName:               source.LicenseName,
		LicenseSPDX:               source.LicenseSPDX,
		Topics:                    append([]string(nil), source.Topics...),
		Stargazers:                map[int]time.Time{},
		NextIssueNumber:           1,
		NextMilestoneNumber:       1,
		CreatedAt:                 now,
		UpdatedAt:                 now,
		PushedAt:                  source.PushedAt,
	}
	// The fork's repo row and its default discussion categories commit in one
	// transaction (STORE-001/002).
	batch := NewPersistBatch(st.Persist)
	batch.Put("repos", strconv.Itoa(repo.ID), repo)

	st.Repos[repo.ID] = repo
	st.ReposByName[fullName] = repo
	st.IndexRepoNameLocked(fullName)
	// A live name no longer redirects.
	delete(st.RepoRedirects, FoldName(fullName))
	st.GitStorages[fullName] = stor
	// The copied storage carries the source's HEAD, which may not be the fork's
	// default branch.
	if err := SetGitHeadBranch(stor, repo.DefaultBranch); err != nil {
		st.Logger.Error().Str("repo", fullName).Err(err).Msg("fork repo: could not point git HEAD at the default branch")
	}

	st.ensureDefaultDiscussionCategoriesBatchLocked(batch, repo.ID)
	// A fork starts from GitHub's default label set, not the parent's.
	st.ensureDefaultLabelsBatchLocked(batch, repo.ID)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "repos", Key: strconv.Itoa(repo.ID), Err: err})
	}
	return repo
}

func BoolPointer(v bool) *bool {
	return &v
}

func RepoHasDiscussions(repo *Repo) bool {
	if repo == nil || repo.HasDiscussions == nil {
		return true
	}
	return *repo.HasDiscussions
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	clone := t.UTC()
	return &clone
}

// cloneRepo returns a deep copy detached from the stored row (STORE-021): every
// mutable reference field is copied so a caller can't observe a concurrent
// in-place mutation (e.g. StarRepo writing Stargazers) nor leak a write back.
// Owner *User stays shallow — detaching users is GetUser's concern. Backs both
// the copy-on-write UpdateRepo path and the read getters.
func cloneRepo(repo *Repo) *Repo {
	if repo == nil {
		return nil
	}
	clone := *repo
	if repo.CopilotReview.CustomInstructions != nil {
		enabled := *repo.CopilotReview.CustomInstructions
		clone.CopilotReview.CustomInstructions = &enabled
	}
	clone.ArchivedAt = cloneTimePtr(repo.ArchivedAt)
	clone.InteractionLimitExpiry = cloneTimePtr(repo.InteractionLimitExpiry)
	if repo.HasDiscussions != nil {
		v := *repo.HasDiscussions
		clone.HasDiscussions = &v
	}
	if repo.HasSponsorships != nil {
		v := *repo.HasSponsorships
		clone.HasSponsorships = &v
	}
	clone.Topics = append([]string(nil), repo.Topics...)
	clone.DeclinedTopics = append([]string(nil), repo.DeclinedTopics...)
	clone.Stargazers = make(map[int]time.Time, len(repo.Stargazers))
	for userID, starredAt := range repo.Stargazers {
		clone.Stargazers[userID] = starredAt
	}
	return &clone
}

// snapshotRepos returns detached clones so a caller can't race an in-place
// element mutation — acutely StarRepo/UnstarRepo writing Stargazers, a fatal
// concurrent map access (STORE-021).
func snapshotRepos(in []*Repo) []*Repo {
	if in == nil {
		return nil
	}
	out := make([]*Repo, len(in))
	for i, r := range in {
		out[i] = cloneRepo(r)
	}
	return out
}

// snapshot* helpers detach a list of store pointers (STORE-021) via each element's clone helper.
func snapshotIssues(in []*Issue) []*Issue {
	if in == nil {
		return nil
	}
	out := make([]*Issue, len(in))
	for i, x := range in {
		out[i] = cloneIssue(x)
	}
	return out
}

func snapshotPullRequests(in []*PullRequest) []*PullRequest {
	if in == nil {
		return nil
	}
	out := make([]*PullRequest, len(in))
	for i, x := range in {
		out[i] = clonePullRequest(x)
	}
	return out
}

func snapshotComments(in []*Comment) []*Comment {
	if in == nil {
		return nil
	}
	out := make([]*Comment, len(in))
	for i, x := range in {
		out[i] = cloneComment(x)
	}
	return out
}

func snapshotOrgs(in []*Org) []*Org {
	if in == nil {
		return nil
	}
	out := make([]*Org, len(in))
	for i, x := range in {
		out[i] = cloneOrg(x)
	}
	return out
}

func snapshotTeams(in []*Team) []*Team {
	if in == nil {
		return nil
	}
	out := make([]*Team, len(in))
	for i, x := range in {
		out[i] = cloneTeam(x)
	}
	return out
}

func snapshotMilestones(in []*Milestone) []*Milestone {
	if in == nil {
		return nil
	}
	out := make([]*Milestone, len(in))
	for i, x := range in {
		out[i] = cloneMilestone(x)
	}
	return out
}

func snapshotAttestations(in []*Attestation) []*Attestation {
	if in == nil {
		return nil
	}
	out := make([]*Attestation, len(in))
	for i, x := range in {
		out[i] = cloneAttestation(x)
	}
	return out
}

func snapshotCodeScanningAlerts(in []*CodeScanningAlert) []*CodeScanningAlert {
	if in == nil {
		return nil
	}
	out := make([]*CodeScanningAlert, len(in))
	for i, x := range in {
		out[i] = cloneCodeScanningAlert(x)
	}
	return out
}

func snapshotCodeSecurityConfigurations(in []*CodeSecurityConfiguration) []*CodeSecurityConfiguration {
	if in == nil {
		return nil
	}
	out := make([]*CodeSecurityConfiguration, len(in))
	for i, x := range in {
		out[i] = cloneCodeSecurityConfiguration(x)
	}
	return out
}

func snapshotDependabotAlerts(in []*DependabotAlert) []*DependabotAlert {
	if in == nil {
		return nil
	}
	out := make([]*DependabotAlert, len(in))
	for i, x := range in {
		out[i] = cloneDependabotAlert(x)
	}
	return out
}

func snapshotDiscussions(in []*Discussion) []*Discussion {
	if in == nil {
		return nil
	}
	out := make([]*Discussion, len(in))
	for i, x := range in {
		out[i] = cloneDiscussion(x)
	}
	return out
}

func snapshotEnterpriseTeams(in []*EnterpriseTeam) []*EnterpriseTeam {
	if in == nil {
		return nil
	}
	out := make([]*EnterpriseTeam, len(in))
	for i, x := range in {
		out[i] = cloneEnterpriseTeam(x)
	}
	return out
}

func snapshotOrgInvitations(in []*OrgInvitation) []*OrgInvitation {
	if in == nil {
		return nil
	}
	out := make([]*OrgInvitation, len(in))
	for i, x := range in {
		out[i] = cloneOrgInvitation(x)
	}
	return out
}

func snapshotPackages(in []*Package) []*Package {
	if in == nil {
		return nil
	}
	out := make([]*Package, len(in))
	for i, x := range in {
		out[i] = clonePackage(x)
	}
	return out
}

func snapshotPackageVersions(in []*PackageVersion) []*PackageVersion {
	if in == nil {
		return nil
	}
	out := make([]*PackageVersion, len(in))
	for i, x := range in {
		out[i] = clonePackageVersion(x)
	}
	return out
}

func snapshotSecretScanningAlerts(in []*SecretScanningAlert) []*SecretScanningAlert {
	if in == nil {
		return nil
	}
	out := make([]*SecretScanningAlert, len(in))
	for i, x := range in {
		out[i] = cloneSecretScanningAlert(x)
	}
	return out
}

func snapshotReviews(in []*PullRequestReview) []*PullRequestReview {
	if in == nil {
		return nil
	}
	out := make([]*PullRequestReview, len(in))
	for i, x := range in {
		out[i] = cloneReview(x)
	}
	return out
}

func snapshotEnterpriseCodeSecurityConfigs(in []*EnterpriseCodeSecurityConfiguration) []*EnterpriseCodeSecurityConfiguration {
	if in == nil {
		return nil
	}
	out := make([]*EnterpriseCodeSecurityConfiguration, len(in))
	for i, x := range in {
		out[i] = cloneEnterpriseCodeSecurityConfig(x)
	}
	return out
}

// RenameRepo renames owner/name to owner/newName, moving its git bytes. The
// filesystem/in-memory move is constant-time under the store lock; the S3
// object-prefix copy is slow, so it runs outside the lock behind a target
// reservation and a crash-recoverable intent (STORE-013).
func (st *Store) RenameRepo(owner, name, newName string) bool {
	release, err := st.BeginRepoOwnerMutation(owner)
	if err != nil {
		st.Logger.Warn().Err(err).Str("owner", owner).Msg("reserve repository owner for rename")
		return false
	}
	defer release()
	if st.renameNeedsSlowMove() {
		return st.moveObjectStoreRepo(owner, name, "", newName)
	}
	return st.renameRepoUnderLock(owner, name, newName)
}

func (st *Store) renameRepoUnderLock(owner, name, newName string) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	// Resolve the source case-insensitively; the target must not collide with a
	// live repo under folding, except itself (a case-only rename must work).
	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		return false
	}
	oldFull := repo.FullName
	canonicalOwner, _, _ := strings.Cut(oldFull, "/")
	newFull := canonicalOwner + "/" + newName
	if oldFull == newFull {
		return true
	}
	if conflict := st.RepoByNameLocked(newFull); conflict != nil && conflict != repo ||
		st.repoNameReservedLocked(newFull) || st.repoNameReservedLocked(oldFull) {
		return false
	}

	// Move the bytes and rebind the storer first, aborting before touching
	// in-memory indexes if either fails. A path-bound storer still addresses the
	// old prefix, so reopen it; an in-memory storer is simply re-keyed.
	if err := moveRepoGitStorage(oldFull, newFull); err != nil {
		st.Logger.Error().Str("from", oldFull).Str("to", newFull).Err(err).Msg("rename repo failed")
		return false
	}
	stor := st.GitStorages[oldFull]
	if stor != nil && repoGitStorageIsPathBound() {
		reopened, err := gitbackend.OpenOrInitGitStorage(context.Background(), newFull)
		if err != nil {
			st.Logger.Error().Str("from", oldFull).Str("to", newFull).Err(errors.Join(err, moveRepoGitStorage(newFull, oldFull))).Msg("rename repo: reopen git storage failed")
			return false
		}
		stor = reopened
	}

	repo.Name = newName
	repo.FullName = newFull
	repo.UpdatedAt = st.CurrentTime()

	st.ReposByName[newFull] = repo
	st.IndexRepoNameLocked(newFull)
	delete(st.ReposByName, oldFull)
	st.UnindexRepoNameLocked(oldFull)
	st.recordRepoRedirectLocked(oldFull, newFull, repo.ID)

	if stor != nil {
		st.GitStorages[newFull] = stor
		delete(st.GitStorages, oldFull)
		st.RekeyWikiGitStorage(oldFull, newFull)
	}
	// Re-key the repos row and every subresource bucket in one transaction, so a
	// crash can't leave the repo split across its old and new names.
	batch := NewPersistBatch(st.Persist)
	batch.Put("repos", strconv.Itoa(repo.ID), repo)
	st.moveRepoKeyLocked(batch, oldFull, newFull)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "repos", Err: err})
	}

	return true
}

// moveObjectStoreRepo moves a repo when its object-prefix copy is too slow to hold the
// lock. It reserves both names, verifies the destination is empty, and records
// a durable intent before copying. The metadata and cleanup decision become
// durable together before the old prefix is purged.
func (st *Store) moveObjectStoreRepo(owner, name, newOwner, newName string) bool {
	st.Mu.Lock()
	// Resolve the source case-insensitively; the target must not collide with a
	// live repo under folding, except itself (a case-only rename must work).
	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		st.Mu.Unlock()
		return false
	}
	oldFull := repo.FullName
	canonicalOwner, _, _ := strings.Cut(oldFull, "/")
	var destinationUser *User
	var destinationOrg *Org
	if newOwner != "" {
		canonicalOwner, destinationUser, destinationOrg = st.repoTransferOwnerLocked(newOwner)
		if canonicalOwner == "" {
			st.Mu.Unlock()
			return false
		}
		newName = repo.Name
	}
	newFull := canonicalOwner + "/" + newName
	if oldFull == newFull {
		st.Mu.Unlock()
		return true
	}
	if conflict := st.RepoByNameLocked(newFull); conflict != nil && conflict != repo ||
		st.repoNameReservedLocked(newFull) || st.repoNameReservedLocked(oldFull) {
		st.Mu.Unlock()
		return false
	}
	repoID := repo.ID
	reopenStorage := st.GitStorages[oldFull] != nil && repoGitStorageIsPathBound()
	st.reserveRepoNameLocked(oldFull)
	st.reserveRepoNameLocked(newFull)
	intent := PendingRename{From: oldFull, To: newFull, Stale: newFull, StartedAt: st.CurrentTime()}
	st.Mu.Unlock()

	if st.RepoPrefixCopy == nil && gitbackend.GitStorageIsObjectStore() {
		if err := checkObjectStoreRenameDestination(newFull); err != nil {
			st.releaseRenameNames(intent)
			st.Logger.Error().Str("to", newFull).Err(err).Msg("rename repo: destination check failed")
			return false
		}
	}
	if err := st.recordRenameIntent(intent); err != nil {
		st.releaseRenameNames(intent)
		st.Logger.Error().Str("from", oldFull).Str("to", newFull).Err(err).Msg("rename repo: record intent failed")
		return false
	}

	// Copy the object graph outside the lock; the source stays intact, so an
	// old-name reader during the copy still finds its bytes.
	if err := st.copyRepoPrefixBytes(oldFull, newFull); err != nil {
		st.finishRenameReservation(intent)
		st.Logger.Error().Str("from", oldFull).Str("to", newFull).Err(err).Msg("rename repo: copy object prefix failed")
		return false
	}
	var reopened gitStorage.Storer
	if reopenStorage {
		var err error
		reopened, err = gitbackend.OpenExistingGitStorage(context.Background(), newFull)
		if err != nil {
			st.finishRenameReservation(intent)
			st.Logger.Error().Str("from", oldFull).Str("to", newFull).Err(err).Msg("rename repo: reopen git storage failed")
			return false
		}
	}

	// A concurrent delete may have removed the source during the copy.
	st.Mu.Lock()
	live := st.Repos[repoID]
	if conflict := st.RepoByNameLocked(newFull); live == nil || live.FullName != oldFull || (conflict != nil && conflict != live) {
		st.Mu.Unlock()
		st.finishRenameReservation(intent)
		return false
	}
	var newOwnerUser *User
	var newOwnerOrg *Org
	if newOwner != "" {
		var currentOwner string
		currentOwner, newOwnerUser, newOwnerOrg = st.repoTransferOwnerLocked(newOwner)
		if currentOwner != canonicalOwner ||
			destinationUser != nil && (newOwnerUser == nil || destinationUser.ID != newOwnerUser.ID) ||
			destinationOrg != nil && (newOwnerOrg == nil || destinationOrg.ID != newOwnerOrg.ID) {
			st.Mu.Unlock()
			st.finishRenameReservation(intent)
			return false
		}
	}
	stor := st.GitStorages[oldFull]
	if reopened != nil {
		stor = reopened
	}

	moved := *live
	moved.Name = newName
	moved.FullName = newFull
	moved.UpdatedAt = st.CurrentTime()
	setRepoTransferOwner(&moved, newOwnerUser, newOwnerOrg)
	batch := NewPersistBatch(st.Persist)
	batch.Put("repos", strconv.Itoa(moved.ID), &moved)
	st.moveRepoKeyLocked(batch, oldFull, newFull)
	intent.Stale = oldFull
	batch.Put(PendingRenamesBucket, PendingRepoRenameKey(newFull), intent)
	err := batch.Commit()
	if err == nil {
		// A queued group commit must finish before the new route becomes
		// visible or cleanup can remove the source of the durable route.
		err = st.Persist.waitForDurableWrites()
	}
	if err != nil {
		st.Mu.Unlock()
		panic(&PersistenceFailure{Op: "batch", Bucket: "repos", Err: err})
	}
	*live = moved
	st.ReposByName[newFull] = live
	st.IndexRepoNameLocked(newFull)
	delete(st.ReposByName, oldFull)
	st.UnindexRepoNameLocked(oldFull)
	st.recordRepoRedirectLocked(oldFull, newFull, live.ID)
	if stor != nil {
		st.GitStorages[newFull] = stor
		delete(st.GitStorages, oldFull)
		st.RekeyWikiGitStorage(oldFull, newFull)
	}
	st.Mu.Unlock()

	st.finishRenameReservation(intent)
	return true
}

func (st *Store) recordRenameIntent(intent PendingRename) error {
	if err := st.Persist.Put(PendingRenamesBucket, PendingRepoRenameKey(intent.To), intent); err != nil {
		return err
	}
	return st.Persist.waitForDurableWrites()
}

func (st *Store) clearRenameIntent(key string) error {
	if err := st.Persist.Delete(PendingRenamesBucket, key); err != nil {
		return err
	}
	return st.Persist.waitForDurableWrites()
}

// finishRenameReservation keeps the unused name reserved until the intent and
// its bytes are gone. Failed cleanup remains durable for recovery.
func (st *Store) finishRenameReservation(intent PendingRename) {
	err := st.cleanupRenameBytes(intent, intent.Stale)
	if err == nil {
		err = st.clearRenameIntent(PendingRepoRenameKey(intent.To))
	}
	if err != nil {
		st.Logger.Warn().Str("repo", intent.Stale).Err(err).Msg("rename repo: cleanup will be retried")
		return
	}
	st.releaseRenameNames(intent)
}

func (st *Store) releaseRenameNames(intent PendingRename) {
	st.Mu.Lock()
	st.releaseRepoNameLocked(intent.From)
	st.releaseRepoNameLocked(intent.To)
	st.Mu.Unlock()
}

// DeleteRepo removes a repo, its cascade and its bytes. Metadata goes first and
// atomically; the bytes go afterwards outside the lock, guarded by a recorded
// deletion intent that a later start can finish.
func (st *Store) DeleteRepo(owner, name string) (bool, error) {
	release, err := st.BeginRepoOwnerMutation(owner)
	if err != nil {
		return false, err
	}
	defer release()
	return st.deleteRepo(owner, name)
}

func (st *Store) deleteRepo(owner, name string) (bool, error) {
	existed, intent, err := st.deleteRepoMetadata(owner, name)
	if err != nil || !existed {
		return existed, err
	}
	return true, st.PurgeDeletedRepoBytes(intent.Name, intent)
}

// PurgeDeletedRepoBytes destroys the git bytes of an already-unregistered repo
// and clears its deletion intent. Nothing can reach the repo now, so the
// object-store round trip needs no lock.
func (st *Store) PurgeDeletedRepoBytes(fullName string, fallback PendingDeletion) error {
	if err := st.Persist.waitForDurableWrites(); err != nil {
		return fmt.Errorf("delete repo %s: commit deletion intent: %w", fullName, err)
	}
	raw, err := st.Persist.Get(PendingDeletionsBucket, PendingRepoDeletionKey(fullName))
	if err != nil {
		return fmt.Errorf("delete repo %s: load deletion intent: %w", fullName, err)
	}
	record := fallback
	if len(raw) > 0 {
		if err := LoadJSON(raw, &record); err != nil {
			return fmt.Errorf("delete repo %s: decode deletion intent: %w", fullName, err)
		}
	}
	if record.Name == "" {
		record.Name = fullName
	}
	if err := st.cleanupDeletedRepo(record); err != nil {
		return fmt.Errorf("delete repo %s external data: %w", fullName, err)
	}
	if err := deleteRepoGitStorage(fullName); err != nil {
		return fmt.Errorf("delete repo %s git storage: %w", fullName, err)
	}
	if err := st.clearDeletionIntent(PendingRepoDeletionKey(fullName)); err != nil {
		return fmt.Errorf("delete repo %s: clear deletion intent: %w", fullName, err)
	}
	st.Mu.Lock()
	st.releaseRepoNameLocked(fullName)
	st.Mu.Unlock()
	return nil
}

func (st *Store) cleanupDeletedRepo(record PendingDeletion) error {
	for _, runtime := range record.CodespaceRuntimes {
		if runtime.ContainerID != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			err := DockerRemoveContainer(ctx, runtime.ContainerID)
			cancel()
			if err != nil {
				return fmt.Errorf("remove codespace container %s: %w", runtime.ContainerID, err)
			}
		}
		switch classifyCodespaceWorkspace(runtime.WorkspaceMount) {
		case codespaceWorkspaceNone, codespaceWorkspaceBorrowed:
		case codespaceWorkspaceScratch:
			if err := os.RemoveAll(runtime.WorkspaceMount); err != nil {
				return fmt.Errorf("remove codespace workspace: %w", err)
			}
		default:
			return fmt.Errorf("refusing to remove codespace workspace outside the temporary directory: %s", runtime.WorkspaceMount)
		}
	}
	for _, key := range record.ObjectKeys {
		if st.ObjectByteStore == nil {
			return fmt.Errorf("object %s requires configured object storage", key)
		}
		if err := st.ObjectByteStore.Delete(context.Background(), key); err != nil {
			return fmt.Errorf("delete object %s: %w", key, err)
		}
	}
	for _, key := range record.ReleaseAssetObjects {
		if st.Releases.ByteStore == nil {
			return fmt.Errorf("release asset object %s requires configured object storage", key)
		}
		if err := st.Releases.ByteStore.Delete(context.Background(), key); err != nil {
			return fmt.Errorf("delete release asset object %s: %w", key, err)
		}
	}
	for _, key := range record.ActionsObjectKeys {
		if st.ActionsArtifacts == nil || st.ActionsArtifacts.ByteStore == nil {
			return fmt.Errorf("actions object %s requires configured object storage", key)
		}
		if err := st.ActionsArtifacts.ByteStore.Delete(context.Background(), key); err != nil {
			return fmt.Errorf("delete Actions object %s: %w", key, err)
		}
	}
	for _, path := range append(record.LocalFiles, record.ReleaseAssetFiles...) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("delete file %s: %w", path, err)
		}
	}
	for _, directory := range record.ActionsDirectories {
		if err := os.RemoveAll(directory); err != nil {
			return fmt.Errorf("delete Actions directory %s: %w", directory, err)
		}
	}
	return nil
}

func (st *Store) deleteRepoMetadata(owner, name string) (bool, PendingDeletion, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	return st.deleteRepoLocked(owner, name)
}

// deleteRepoLocked purges the repo from memory and, in one transaction, from
// the database. Caller holds st.Mu and must call PurgeDeletedRepoBytes
// afterwards to finish the deletion.
func (st *Store) deleteRepoLocked(owner, name string) (bool, PendingDeletion, error) {
	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		return false, PendingDeletion{}, nil
	}
	// Cascades below key off the canonical name.
	fullName := repo.FullName
	st.dropRepoRedirectsLocked(repo.ID)

	intent := st.repoDeletionIntentLocked(repo)
	planIDs, logIDs := st.repoWorkflowCleanupIDsLocked(fullName)
	var completeActionsDeletion func(*PersistBatch)
	if st.ActionsArtifacts != nil {
		completeActionsDeletion = st.ActionsArtifacts.prepareRepositoryDeletion(fullName, logIDs, &intent)
	}
	sort.Strings(intent.ActionsObjectKeys)
	sort.Strings(intent.ActionsDirectories)
	if err := st.Persist.Put(PendingDeletionsBucket, PendingRepoDeletionKey(fullName), intent); err != nil {
		if completeActionsDeletion != nil {
			completeActionsDeletion(nil)
		}
		return true, PendingDeletion{}, fmt.Errorf("delete repo %s: record deletion intent: %w", fullName, err)
	}
	st.reserveRepoNameLocked(fullName)
	batch := NewPersistBatch(st.Persist)
	if completeActionsDeletion != nil {
		completeActionsDeletion(batch)
	}
	for planID := range planIDs {
		delete(st.TimelineRecords, planID)
		batch.Delete("timeline_records", planID)
	}
	for logID := range logIDs {
		delete(st.LogFiles, logID)
	}

	delete(st.Repos, repo.ID)
	delete(st.ReposByName, fullName)
	st.UnindexRepoNameLocked(fullName)
	delete(st.GitStorages, fullName)
	st.DropWikiGitStorage(fullName)
	batch.Delete("repos", strconv.Itoa(repo.ID))

	// Cascade: purge everything keyed to this repo from memory and the DB. IDs
	// restart from surviving maxima after a reload, so leftovers would be
	// inherited by a recreated same-name repo.
	for _, h := range st.Hooks[fullName] {
		delete(st.HookDeliveries, h.ID)
		batch.Delete("hook_deliveries", strconv.Itoa(h.ID))
	}
	delete(st.Hooks, fullName)
	delete(st.RepoSecrets, fullName)
	delete(st.RepoVariables, fullName)
	delete(st.RepoCollaborators, fullName)
	delete(st.RepoAutolinks, fullName)
	// LFS bytes are content-addressed and shared across repos, so deletion drops
	// membership rows, not bytes.
	delete(st.LFSObjects, fullName)
	delete(st.LFSLocks, fullName)
	delete(st.RepoInvitations, fullName)
	delete(st.RepoDeployKeys, fullName)
	delete(st.CheckSuitePrefs, fullName)
	delete(st.RepoActionsPermissions, fullName)
	delete(st.DependabotSecrets, fullName)
	delete(st.CodeScanningDefaultSetups, fullName)
	delete(st.CodeQualitySetups, fullName)
	delete(st.RepoCustomPropertyValues, fullName)
	if ownerLogin, _, ok := strings.Cut(fullName, "/"); ok {
		st.dropRepoExternalPropertyValuesLocked(batch, ownerLogin, repo.ID)
	}
	delete(st.RepoImmutableReleases, fullName)
	delete(st.AgentsRepoSecrets, fullName)
	delete(st.AgentsRepoVariables, fullName)
	delete(st.SecretScanningPushPlaceholders, fullName)
	delete(st.SecretScanningPushBypasses, fullName)
	st.deleteRepoFullNameReferencesLocked(batch, fullName)
	st.deleteNotificationRepoKeyBatchLocked(batch, fullName)
	st.CommitStatuses.deleteRepoKeyBatch(fullName, batch)
	commitCommentIDs := st.CommitComments.IDsForRepo(repo.ID)
	st.CommitComments.deleteRepoBatch(repo.ID, batch)
	st.Reactions.DeleteParentsBatch("commit_comment", commitCommentIDs, batch)
	for id, alert := range st.SecretScanningAlerts {
		if alert.RepoKey == fullName {
			delete(st.SecretScanningAlerts, id)
			batch.Delete("secret_scanning_alerts", strconv.Itoa(id))
		}
	}
	delete(st.SecretScanningAlertsByRepo, fullName)
	delete(st.SecretScanningNextNumber, fullName)
	batch.Delete("hooks", fullName)
	batch.Delete("repo_secrets", fullName)
	batch.Delete("repo_variables", fullName)
	batch.Delete("repo_collaborators", fullName)
	batch.Delete("repo_autolinks", fullName)
	batch.Delete("lfs_objects", fullName)
	batch.Delete("lfs_locks", fullName)
	batch.Delete("repo_invitations", fullName)
	batch.Delete("repo_deploy_keys", fullName)
	batch.Delete("check_suite_prefs", fullName)
	batch.Delete("repo_actions_permissions", fullName)
	batch.Delete("dependabot_secrets", fullName)
	batch.Delete("code_scanning_default_setups", fullName)
	batch.Delete("code_quality_setups", fullName)
	batch.Delete("repo_custom_property_values", fullName)
	batch.Delete("repo_immutable_releases", fullName)
	batch.Delete("agents_repo_secrets", fullName)
	batch.Delete("agents_repo_variables", fullName)
	batch.Delete("secret_scanning_push_placeholders", fullName)
	batch.Delete("secret_scanning_push_bypasses", fullName)
	for id, suite := range st.CheckSuites {
		if suite.RepoKey == fullName {
			delete(st.CheckSuites, id)
			batch.Delete("check_suites", strconv.FormatInt(id, 10))
		}
	}
	for id, run := range st.CheckRuns {
		if run.RepoKey == fullName {
			delete(st.CheckRuns, id)
			batch.Delete("check_runs", strconv.FormatInt(id, 10))
		}
	}
	for id, wf := range st.Workflows {
		if wf.RepoFullName == fullName {
			delete(st.Workflows, id)
			st.UnindexWorkflowLocked(wf)
			// Job stubs, plan scopes, log masks and console lines are
			// replica-local; drop them with the run (LogFiles are handled via
			// the logIDs collected above).
			st.DropWorkflowJobStateLocked(wf)
			for _, attempt := range st.WorkflowAttempts[wf.RunID] {
				st.DropWorkflowJobStateLocked(attempt)
			}
			batch.Delete("workflows", id)
			delete(st.WorkflowAttempts, wf.RunID)
			batch.Delete("workflow_attempts", strconv.Itoa(wf.RunID))
		}
	}
	for runID, attempts := range st.WorkflowAttempts {
		kept := attempts[:0]
		for _, wf := range attempts {
			if wf.RepoFullName != fullName {
				kept = append(kept, wf)
			}
		}
		if len(kept) == len(attempts) {
			continue
		}
		st.WorkflowAttempts[runID] = kept
		if len(kept) == 0 {
			batch.Delete("workflow_attempts", strconv.Itoa(runID))
		} else {
			batch.Put("workflow_attempts", strconv.Itoa(runID), kept)
		}
	}
	for id, alert := range st.CodeScanningAlerts {
		if alert.RepoKey == fullName {
			delete(st.CodeScanningAlerts, id)
			batch.Delete("code_scanning_alerts", strconv.Itoa(id))
		}
	}
	delete(st.CodeScanningAlertsByRepo, fullName)
	delete(st.CodeScanningNextNumber, fullName)
	for id, analysis := range st.CodeScanningAnalyses {
		if analysis.RepoKey == fullName {
			delete(st.CodeScanningAnalyses, id)
			batch.Delete("code_scanning_analyses", strconv.Itoa(id))
		}
	}
	delete(st.CodeScanningAnalysesByRepo, fullName)
	for key, fix := range st.CodeScanningAutofixes {
		if fix.RepoKey == fullName {
			delete(st.CodeScanningAutofixes, key)
			batch.Delete("code_scanning_autofixes", key)
		}
	}
	for id, up := range st.SARIFUploads {
		if up.RepoKey == fullName {
			delete(st.SARIFUploads, id)
			batch.Delete("sarif_uploads", id)
		}
	}
	for id, db := range st.CodeQLDatabases {
		if db.RepoKey == fullName {
			delete(st.CodeQLDatabases, id)
			batch.Delete("codeql_databases", strconv.Itoa(id))
		}
	}
	delete(st.CodeQLDatabasesByRepo, fullName)
	for id, va := range st.CodeQLVariantAnalyses {
		if va.ControllerRepoKey == fullName {
			delete(st.CodeQLVariantAnalyses, id)
			batch.Delete("codeql_variant_analyses", strconv.Itoa(id))
		}
	}
	for id, attestation := range st.Attestations {
		if attestation.RepoID == repo.ID {
			delete(st.Attestations, id)
			batch.Delete("attestations", strconv.Itoa(id))
		}
	}
	for id, alert := range st.DependabotAlerts {
		if alert.RepoKey == fullName {
			delete(st.DependabotAlerts, id)
			batch.Delete("dependabot_alerts", strconv.Itoa(id))
		}
	}
	delete(st.DependabotAlertsByRepo, fullName)
	delete(st.DependabotNextNumber, fullName)
	for id, rs := range st.Rulesets {
		if rs.RepoID == repo.ID {
			delete(st.Rulesets, id)
			batch.Delete("repo_rulesets", strconv.Itoa(id))
		}
	}
	for id, suite := range st.RulesetSuites {
		if suite.RepositoryID == repo.ID {
			delete(st.RulesetSuites, id)
			batch.Delete("ruleset_suites", strconv.Itoa(id))
		}
	}
	st.deleteActionsPoliciesLocked(repo.ID, 0, batch)
	for id, project := range st.ProjectClassic {
		if project.RepoKey == fullName {
			delete(st.ProjectClassic, id)
			batch.Delete("projects_classic", strconv.Itoa(id))
			for columnID, column := range st.ProjectColumns {
				if column.ProjectID == id {
					delete(st.ProjectColumns, columnID)
					batch.Delete("project_columns", strconv.Itoa(columnID))
					for cardID, card := range st.ProjectCards {
						if card.ColumnID == columnID {
							delete(st.ProjectCards, cardID)
							batch.Delete("project_cards", strconv.Itoa(cardID))
						}
					}
				}
			}
		}
	}
	for id, cs := range st.Codespaces {
		if cs.RepoKey == fullName {
			delete(st.Codespaces, id)
			delete(st.CodespacesByName, cs.Name)
			batch.Delete("codespaces", strconv.Itoa(id))
		}
	}
	// Filter the authoritative package set by owner, not the PackagesByOwnerKey
	// index: a soft-deleted package leaves that index but stays in st.Packages,
	// so iterating the index orphaned its rows and file bytes (STORE-028).
	for pkgID, pkg := range st.Packages {
		if pkg.OwnerKey != fullName {
			continue
		}
		delete(st.Packages, pkgID)
		batch.Delete("packages", strconv.Itoa(pkg.ID))
		for versionID := range st.PackageVersionsByPackage[pkg.ID] {
			delete(st.PackageVersions, versionID)
			batch.Delete("package_versions", strconv.Itoa(versionID))
			for fileID, file := range st.PackageFiles {
				if file.VersionID == versionID {
					delete(st.PackageFiles, fileID)
					batch.Delete("package_files", strconv.Itoa(fileID))
				}
			}
			delete(st.PackageFilesByVersion, versionID)
		}
		delete(st.PackageVersionsByPackage, pkg.ID)
	}
	delete(st.PackagesByOwnerKey, fullName)
	for id, alert := range st.SecurityAdvisories {
		if alert.RepoID == repo.ID {
			delete(st.SecurityAdvisories, id)
			batch.Delete("security_advisories", strconv.Itoa(id))
		}
	}
	delete(st.SecurityAdvisoriesByRepo, fullName)
	batch.Delete("security_advisories", fullName)
	st.deleteRepoIDReferencesLocked(batch, repo.ID)
	for _, envID := range st.Deployments.DeleteRepoBatch(repo.ID, batch) {
		if _, ok := st.EnvBranchPolicies[envID]; ok {
			delete(st.EnvBranchPolicies, envID)
			batch.Delete("env_branch_policies", strconv.Itoa(envID))
		}
		if _, ok := st.EnvProtectionRules[envID]; ok {
			delete(st.EnvProtectionRules, envID)
			batch.Delete("env_protection_rules", strconv.Itoa(envID))
		}
	}
	for k := range st.EnvSecrets {
		repoKey, _, found := strings.Cut(k, "\x1f")
		if found && repoKey == fullName {
			delete(st.EnvSecrets, k)
			batch.Delete("env_secrets", k)
		}
	}
	for k := range st.EnvVariables {
		repoKey, _, found := strings.Cut(k, "\x1f")
		if found && repoKey == fullName {
			delete(st.EnvVariables, k)
			batch.Delete("env_variables", k)
		}
	}
	issueIDs := map[int]bool{}
	for _, issue := range st.Issues {
		if issue.RepoID == repo.ID {
			issueIDs[issue.ID] = true
		}
	}
	prIDs := map[int]bool{}
	for _, pr := range st.PullRequests {
		if pr.RepoID == repo.ID {
			prIDs[pr.ID] = true
		}
	}
	st.deleteRepoIssueAndPullChildrenLocked(batch, repo.ID, issueIDs, prIDs)
	for id, label := range st.Labels {
		if label.RepoID == repo.ID {
			delete(st.Labels, id)
			batch.Delete("labels", strconv.Itoa(id))
		}
	}
	for id, milestone := range st.Milestones {
		if milestone.RepoID == repo.ID {
			delete(st.Milestones, id)
			batch.Delete("milestones", strconv.Itoa(id))
		}
	}
	for id, issue := range st.Issues {
		if issue.RepoID == repo.ID {
			delete(st.Issues, id)
			st.unindexIssueLocked(issue)
			batch.Delete("issues", strconv.Itoa(id))
		}
	}
	delete(st.IssuesByRepo, repo.ID)
	for id, pr := range st.PullRequests {
		if pr.RepoID == repo.ID {
			delete(st.PullRequests, id)
			st.unindexPullLocked(pr)
			batch.Delete("pull_requests", strconv.Itoa(id))
		}
	}
	delete(st.PullsByRepo, repo.ID)
	releaseIDs := st.Releases.deleteAllForRepoBatch(repo.ID, batch)
	st.Reactions.DeleteParentsBatch("release", releaseIDs, batch)

	// Comments first: they reference discussions.
	for id, c := range st.DiscussionComments {
		if d := st.Discussions[c.DiscussionID]; d != nil && d.RepoID == repo.ID {
			delete(st.DiscussionComments, id)
			batch.Delete("discussion_comments", strconv.Itoa(id))
		}
	}
	for id, d := range st.Discussions {
		if d.RepoID == repo.ID {
			delete(st.Discussions, id)
			batch.Delete("discussions", strconv.Itoa(id))
		}
	}
	for id, cat := range st.DiscussionCategories {
		if cat.RepoID == repo.ID {
			delete(st.DiscussionCategories, id)
			batch.Delete("discussion_categories", strconv.Itoa(id))
		}
	}

	// Branch protection is keyed "repoID:branch", pages builds by "owner/name".
	st.Misc.Mu.Lock()
	bpPrefix := strconv.Itoa(repo.ID) + ":"
	for key := range st.Misc.BranchProtection {
		if strings.HasPrefix(key, bpPrefix) {
			delete(st.Misc.BranchProtection, key)
			batch.Delete("branch_protection", key)
		}
	}
	for key := range st.Misc.BranchProtectionExtras {
		if strings.HasPrefix(key, bpPrefix) {
			delete(st.Misc.BranchProtectionExtras, key)
			batch.Delete("branch_protection_extras", key)
		}
	}
	delete(st.Misc.PagesBuilds, fullName)
	batch.Delete("pages_builds", fullName)
	st.Misc.Mu.Unlock()

	if err := batch.Commit(); err != nil {
		return true, PendingDeletion{}, fmt.Errorf("delete repo %s: %w", fullName, err)
	}
	return true, intent, nil
}

func (st *Store) repoWorkflowCleanupIDsLocked(fullName string) (map[string]bool, map[int]bool) {
	planIDs := map[string]bool{}
	addWorkflow := func(workflow *Workflow) {
		if workflow == nil || workflow.RepoFullName != fullName {
			return
		}
		for _, job := range workflow.Jobs {
			if job != nil && job.PlanID != "" {
				planIDs[job.PlanID] = true
			}
		}
	}
	for _, workflow := range st.Workflows {
		addWorkflow(workflow)
	}
	for _, attempts := range st.WorkflowAttempts {
		for _, workflow := range attempts {
			addWorkflow(workflow)
		}
	}
	logIDs := map[int]bool{}
	for planID := range planIDs {
		for _, record := range st.TimelineRecords[planID] {
			if record != nil && record.Log != nil && record.Log.ID != 0 {
				logIDs[record.Log.ID] = true
			}
		}
	}
	return planIDs, logIDs
}

func (st *Store) repoDeletionIntentLocked(repo *Repo) PendingDeletion {
	record := PendingDeletion{
		Kind:      "repo",
		Name:      repo.FullName,
		RepoID:    repo.ID,
		StartedAt: st.CurrentTime(),
	}
	addObject := func(key string) {
		if key != "" {
			record.ObjectKeys = append(record.ObjectKeys, key)
		}
	}
	addPackageFile := func(path string) {
		if path == "" {
			return
		}
		if st.ObjectByteStore != nil {
			addObject(path)
		} else {
			record.LocalFiles = append(record.LocalFiles, path)
		}
	}
	for _, cs := range st.Codespaces {
		if cs.RepoKey == repo.FullName {
			record.CodespaceRuntimes = append(record.CodespaceRuntimes, pendingCodespaceRuntime{
				ContainerID: cs.ContainerID, WorkspaceMount: cs.WorkspaceMount,
			})
		}
	}
	// Authoritative set filtered by owner (soft-deleted packages included), so
	// their file bytes are still scheduled for external cleanup (STORE-028).
	for _, pkg := range st.Packages {
		if pkg.OwnerKey != repo.FullName {
			continue
		}
		for versionID := range st.PackageVersionsByPackage[pkg.ID] {
			for _, file := range st.PackageFilesByVersion[versionID] {
				addPackageFile(file.StoragePath)
			}
		}
	}
	if st.ObjectByteStore != nil {
		for _, db := range st.CodeQLDatabasesByRepo[repo.FullName] {
			addObject(db.StoragePath)
		}
		for _, analysis := range st.CodeQLVariantAnalyses {
			if analysis.ControllerRepoKey == repo.FullName {
				addObject(analysis.StoragePath)
			}
		}
		for _, attestation := range st.Attestations {
			if attestation.RepoID == repo.ID {
				addObject(attestation.StoragePath)
			}
		}
	}
	pageKeys, _ := st.pagesPublicationKeysLocked(repo.ID)
	for key := range pageKeys {
		addObject(key)
	}
	st.Releases.appendRepoCleanup(repo.ID, &record)
	sort.Strings(record.ObjectKeys)
	sort.Strings(record.LocalFiles)
	sort.Strings(record.ReleaseAssetObjects)
	sort.Strings(record.ReleaseAssetFiles)
	sort.Strings(record.ActionsObjectKeys)
	sort.Strings(record.ActionsDirectories)
	return record
}

// repoGitStorageIsPathBound reports whether a storer addresses its bytes by
// path. An in-memory storer does not, so it survives a rename in place while a
// path-bound one must be reopened.
func repoGitStorageIsPathBound() bool {
	return gitbackend.GitDataDir() != "" || gitbackend.GitStorageIsObjectStore()
}

// moveRepoGitStorage moves a repo's git bytes and its wiki's; the wiki lives at
// its own storage key, so moving only the repo would strand it.
func moveRepoGitStorage(oldFull, newFull string) error {
	if err := moveOneGitStoragePrefix(oldFull, newFull); err != nil {
		return err
	}
	if err := moveOneGitStoragePrefix(WikiStorageName(oldFull), WikiStorageName(newFull)); err != nil {
		return errors.Join(err, moveOneGitStoragePrefix(newFull, oldFull))
	}
	return nil
}

func moveOneGitStoragePrefix(oldFull, newFull string) error {
	if err := gitstore.ValidateRepoStorageFullName(oldFull); err != nil {
		return err
	}
	if err := gitstore.ValidateRepoStorageFullName(newFull); err != nil {
		return err
	}
	if gitDir := gitbackend.GitDataDir(); gitDir != "" {
		oldDir, err := gitstore.RepoGitDirPath(gitDir, oldFull)
		if err != nil {
			return err
		}
		newDir, err := gitstore.RepoGitDirPath(gitDir, newFull)
		if err != nil {
			return err
		}
		if _, statErr := os.Stat(oldDir); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(newDir), 0o750); err != nil {
			return fmt.Errorf("create git directory %s: %w", filepath.Dir(newDir), err)
		}
		if err := os.Rename(oldDir, newDir); err != nil {
			return fmt.Errorf("move git directory %s -> %s: %w", oldDir, newDir, err)
		}
	}
	return nil
}

// deleteRepoGitStorage purges a repository's git bytes and its wiki's.
func deleteRepoGitStorage(fullName string) error {
	if gitbackend.GitStorageIsObjectStore() {
		return deleteRepoGitStorageS3(fullName)
	}
	if err := deleteOneGitStoragePrefix(fullName); err != nil {
		return err
	}
	return deleteOneGitStoragePrefix(WikiStorageName(fullName))
}

func deleteOneGitStoragePrefix(fullName string) error {
	if err := gitstore.ValidateRepoStorageFullName(fullName); err != nil {
		return err
	}
	if gitDir := gitbackend.GitDataDir(); gitDir != "" {
		repoDir, err := gitstore.RepoGitDirPath(gitDir, fullName)
		if err != nil {
			return err
		}
		if err := os.RemoveAll(repoDir); err != nil {
			return fmt.Errorf("remove filesystem git directory %s: %w", repoDir, err)
		}
	}
	return nil
}

// renameNeedsSlowMove reports whether a rename must move bytes through a slow
// backend (S3), in which case RenameRepo copies outside the lock. A test seam
// forces the slow path without a live S3 backend.
func (st *Store) renameNeedsSlowMove() bool {
	if st.RepoPrefixCopy != nil {
		return true
	}
	return gitbackend.GitStorageIsObjectStore()
}

// copyRepoPrefixBytes/deleteRepoPrefixBytes run the slow object-store prefix
// moves through the test seam when set, else the real S3 helpers.
func (st *Store) copyRepoPrefixBytes(oldFull, newFull string) error {
	if st.RepoPrefixCopy != nil {
		return st.RepoPrefixCopy(oldFull, newFull)
	}
	return copyRepoGitStorageS3(oldFull, newFull)
}

func (st *Store) deleteRepoPrefixBytes(fullName string) error {
	if st.RepoPrefixDelete != nil {
		return st.RepoPrefixDelete(fullName)
	}
	return deleteRepoGitStorageS3(fullName)
}

func checkObjectStoreRenameDestination(fullName string) error {
	objectStore, err := gitbackend.GetStore(context.Background())
	if err != nil || objectStore == nil {
		return err
	}
	if err := objectStore.RequireEmptyRepository(fullName); err != nil {
		return err
	}
	return objectStore.RequireEmptyRepository(WikiStorageName(fullName))
}

func (st *Store) cleanupRenameBytes(intent PendingRename, stale string) error {
	if stale == intent.To && st.RepoPrefixCopy == nil && gitbackend.GitStorageIsObjectStore() {
		objectStore, err := gitbackend.GetStore(context.Background())
		if err != nil {
			return err
		}
		if objectStore != nil {
			repoErr := objectStore.CancelRename(intent.From, intent.To)
			wikiErr := objectStore.CancelRename(WikiStorageName(intent.From), WikiStorageName(intent.To))
			if err := errors.Join(repoErr, wikiErr); err != nil {
				return err
			}
		}
	}
	return st.deleteRepoPrefixBytes(stale)
}

// copyRepoGitStorageS3 fences and copies the source repository and wiki.
func copyRepoGitStorageS3(oldFull, newFull string) error {
	if err := gitstore.ValidateRepoStorageFullName(oldFull); err != nil {
		return err
	}
	if err := gitstore.ValidateRepoStorageFullName(newFull); err != nil {
		return err
	}
	objectStore, err := gitbackend.GetStore(context.Background())
	if err != nil {
		return fmt.Errorf("resolve S3 git storage: %w", err)
	}
	if objectStore == nil {
		return nil
	}
	if err := objectStore.PrepareRename(oldFull, newFull); err != nil {
		return fmt.Errorf("copy S3 object prefix: %w", err)
	}
	if err := objectStore.PrepareOptionalRename(WikiStorageName(oldFull), WikiStorageName(newFull)); err != nil {
		return fmt.Errorf("copy S3 wiki prefix: %w", err)
	}
	return nil
}

// deleteRepoGitStorageS3 purges an S3 object prefix (no filesystem side effects).
func deleteRepoGitStorageS3(fullName string) error {
	if err := gitstore.ValidateRepoStorageFullName(fullName); err != nil {
		return err
	}
	objectStore, err := gitbackend.GetStore(context.Background())
	if err != nil {
		return fmt.Errorf("resolve S3 git storage: %w", err)
	}
	if objectStore == nil {
		return nil
	}
	if err := objectStore.DeleteRepository(fullName); err != nil {
		return fmt.Errorf("purge S3 object prefix: %w", err)
	}
	if err := objectStore.DeleteRepository(WikiStorageName(fullName)); err != nil {
		return fmt.Errorf("purge S3 wiki prefix: %w", err)
	}
	return nil
}

func (st *Store) deleteRepoIDReferencesLocked(batch *PersistBatch, repoID int) {
	delete(st.RepoImports, repoID)
	delete(st.DependencySnapshots, repoID)
	delete(st.PagesDeployments, repoID)
	batch.Delete("repo_imports", strconv.Itoa(repoID))
	batch.Delete("dependency_snapshots", strconv.Itoa(repoID))
	batch.Delete("pages_deployments", strconv.Itoa(repoID))
	for id, exp := range st.SBOMExports {
		if exp.RepoID == repoID {
			delete(st.SBOMExports, id)
			batch.Delete("sbom_exports", id)
		}
	}
	for id, automation := range st.AgentAutomations {
		if automation.RepoID == repoID {
			delete(st.AgentAutomations, id)
			batch.Delete("agent_automations", id)
		}
	}
	for id, tag := range st.AgentAutomationTags {
		if tag.RepoID == repoID {
			delete(st.AgentAutomationTags, id)
			batch.Delete("agent_automation_tags", id)
		}
	}
	for id, task := range st.AgentTasks {
		if task.RepoID == repoID {
			delete(st.AgentTasks, id)
			batch.Delete("agent_tasks", id)
		}
	}
	if st.EnterpriseSettings != nil {
		if kept, changed := removeRepoIDFromList(st.EnterpriseSettings.DependabotAccessibleRepoIDs, repoID); changed {
			st.EnterpriseSettings.DependabotAccessibleRepoIDs = kept
			batch.Put("enterprise_settings", "enterprise", st.EnterpriseSettings)
		}
	}
	for id, a := range st.RepoActivities {
		if a.RepoID == repoID {
			delete(st.RepoActivities, id)
			batch.Delete("repo_activity", strconv.Itoa(id))
		}
	}
	for key, bucket := range st.RepoCloneTraffic {
		if bucket.RepoID == repoID {
			delete(st.RepoCloneTraffic, key)
			batch.Delete("repo_traffic_clones", key)
		}
	}
	for key, sub := range st.RepoSubscriptions {
		if sub != nil && sub.RepoID == repoID {
			delete(st.RepoSubscriptions, key)
			batch.Delete("repo_subscriptions", key)
		}
	}
	delete(st.EnterpriseCodeSecurityRepoConfigs, repoID)
	batch.Delete("enterprise_code_security_attachments", strconv.Itoa(repoID))
	for orgLogin, attachments := range st.CodeSecurityRepoAttachments {
		if _, ok := attachments[repoID]; !ok {
			continue
		}
		delete(attachments, repoID)
		if len(attachments) == 0 {
			delete(st.CodeSecurityRepoAttachments, orgLogin)
			batch.Delete("code_security_repo_attachments", orgLogin)
			continue
		}
		batch.Put("code_security_repo_attachments", orgLogin, attachments)
	}
	for orgLogin, ids := range st.DependabotRepositoryAccess {
		if kept, changed := removeRepoIDFromList(ids, repoID); changed {
			if len(kept) == 0 {
				delete(st.DependabotRepositoryAccess, orgLogin)
				batch.Delete("dependabot_repo_access", orgLogin)
			} else {
				st.DependabotRepositoryAccess[orgLogin] = kept
				batch.Put("dependabot_repo_access", orgLogin, kept)
			}
		}
	}
	for _, inst := range st.Installations {
		if kept, changed := removeRepoIDFromList(inst.SelectedRepoIDs, repoID); changed {
			inst.SelectedRepoIDs = kept
			batch.Put("installations", strconv.Itoa(inst.ID), inst)
		}
	}
	for token, t := range st.InstallationTokens {
		if kept, changed := removeRepoIDFromList(t.RepositoryIDs, repoID); changed {
			t.RepositoryIDs = kept
			batch.Put("installation_tokens", token, t)
		}
	}
	for orgLogin, p := range st.OrgActionsPermissions {
		changed := false
		if kept, ok := removeRepoIDFromList(p.SelectedRepositoryIDs, repoID); ok {
			p.SelectedRepositoryIDs = kept
			changed = true
		}
		if kept, ok := removeRepoIDFromList(p.SelfHostedRunnersSelectedRepoIDs, repoID); ok {
			p.SelfHostedRunnersSelectedRepoIDs = kept
			changed = true
		}
		if changed {
			batch.Put("org_actions_permissions", orgLogin, p)
		}
	}
	for _, g := range st.RunnerGroups {
		if kept, changed := removeRepoIDFromList(g.SelectedRepoIDs, repoID); changed {
			g.SelectedRepoIDs = kept
			batch.Put("runner_groups", strconv.Itoa(g.ID), g)
		}
	}
	for orgLogin, m := range st.OrgSecrets {
		if removeRepoIDFromOrgSecrets(m, repoID) {
			batch.Put("org_secrets", orgLogin, m)
		}
	}
	for orgLogin, m := range st.OrgVariables {
		if removeRepoIDFromActionsVariables(m, repoID) {
			batch.Put("org_variables", orgLogin, m)
		}
	}
	for orgLogin, m := range st.AgentsOrgSecrets {
		if removeRepoIDFromOrgSecrets(m, repoID) {
			batch.Put("agents_org_secrets", orgLogin, m)
		}
	}
	for orgLogin, m := range st.AgentsOrgVariables {
		if removeRepoIDFromActionsVariables(m, repoID) {
			batch.Put("agents_org_variables", orgLogin, m)
		}
	}
	for orgLogin, m := range st.DependabotOrgSecrets {
		changed := false
		for _, sec := range m {
			if kept, ok := removeRepoIDFromList(sec.SelectedRepoIDs, repoID); ok {
				sec.SelectedRepoIDs = kept
				changed = true
			}
		}
		if changed {
			batch.Put("dependabot_org_secrets", orgLogin, m)
		}
	}
	for scope, m := range st.CodespaceSecrets {
		changed := false
		for _, sec := range m {
			if kept, ok := removeRepoIDFromList(sec.SelectedRepoIDs, repoID); ok {
				sec.SelectedRepoIDs = kept
				changed = true
			}
		}
		if changed {
			if len(m) == 0 {
				batch.Delete("codespace_secrets", scope)
			} else {
				batch.Put("codespace_secrets", scope, m)
			}
		}
	}
	for orgLogin, p := range st.CopilotCodingAgentPerms {
		if kept, changed := removeRepoIDFromList(p.SelectedRepositoryIDs, repoID); changed {
			p.SelectedRepositoryIDs = kept
			batch.Put("copilot_coding_agent_permissions", p.OrgLogin, p)
			st.CopilotCodingAgentPerms[orgLogin] = p
		}
	}
	for orgLogin, regs := range st.OrgPrivateRegistries {
		changed := false
		for _, reg := range regs {
			if kept, ok := removeRepoIDFromList(reg.SelectedRepositoryIDs, repoID); ok {
				reg.SelectedRepositoryIDs = kept
				changed = true
			}
		}
		if changed {
			batch.Put("org_private_registries", orgLogin, regs)
		}
	}
	for orgLogin, settings := range st.OrgImmutableReleases {
		if kept, changed := removeRepoIDFromList(settings.SelectedRepositoryIDs, repoID); changed {
			settings.SelectedRepositoryIDs = kept
			batch.Put("org_immutable_releases", orgLogin, settings)
		}
	}
	for id, va := range st.CodeQLVariantAnalyses {
		if va.ControllerRepoKey != "" {
			if repo := st.ReposByName[va.ControllerRepoKey]; repo != nil && repo.ID == repoID {
				delete(st.CodeQLVariantAnalyses, id)
				batch.Delete("codeql_variant_analyses", strconv.Itoa(id))
				continue
			}
		}
		changed := false
		scanned := va.ScannedRepositories[:0]
		for _, task := range va.ScannedRepositories {
			if task.RepoID == repoID {
				changed = true
				continue
			}
			scanned = append(scanned, task)
		}
		if changed {
			va.ScannedRepositories = scanned
		}
		if kept, ok := removeRepoIDFromList(va.NoCodeQLDBRepos, repoID); ok {
			va.NoCodeQLDBRepos = kept
			changed = true
		}
		if changed {
			batch.Put("codeql_variant_analyses", strconv.Itoa(id), va)
		}
	}
}

func (st *Store) deleteRepoFullNameReferencesLocked(batch *PersistBatch, fullName string) {
	st.deleteSecretScanningCustomPatternsLocked(batch, "repo:"+fullName)
	for _, team := range st.Teams {
		changed := false
		kept := team.RepoNames[:0]
		for _, repoName := range team.RepoNames {
			if repoName == fullName {
				changed = true
				continue
			}
			kept = append(kept, repoName)
		}
		if changed {
			team.RepoNames = kept
			if team.RepoPermissions != nil {
				delete(team.RepoPermissions, fullName)
			}
			team.UpdatedAt = st.CurrentTime()
			batch.Put("teams", strconv.Itoa(team.ID), team)
		}
	}
	for id, rec := range st.ArtifactStorageRecords {
		if rec.GitHubRepository == fullName {
			delete(st.ArtifactStorageRecords, id)
			batch.Delete("artifact_storage_records", strconv.Itoa(id))
		}
	}
	for id, rec := range st.ArtifactDeploymentRecords {
		if rec.GitHubRepository == fullName {
			delete(st.ArtifactDeploymentRecords, id)
			batch.Delete("artifact_deployment_records", strconv.Itoa(id))
		}
	}
}

func removeRepoIDFromList(ids []int, repoID int) ([]int, bool) {
	kept := ids[:0]
	changed := false
	for _, id := range ids {
		if id == repoID {
			changed = true
			continue
		}
		kept = append(kept, id)
	}
	return kept, changed
}

func removeRepoIDFromOrgSecrets(secrets map[string]*OrgSecret, repoID int) bool {
	changed := false
	for _, sec := range secrets {
		if kept, ok := removeRepoIDFromList(sec.SelectedRepoIDs, repoID); ok {
			sec.SelectedRepoIDs = kept
			changed = true
		}
	}
	return changed
}

func removeRepoIDFromActionsVariables(vars map[string]*ActionsVariable, repoID int) bool {
	changed := false
	for _, v := range vars {
		if kept, ok := removeRepoIDFromList(v.SelectedRepoIDs, repoID); ok {
			v.SelectedRepoIDs = kept
			changed = true
		}
	}
	return changed
}

func (st *Store) deleteRepoIssueAndPullChildrenLocked(batch *PersistBatch, repoID int, issueIDs, prIDs map[int]bool) {
	if len(issueIDs) == 0 && len(prIDs) == 0 {
		return
	}
	for issueID := range issueIDs {
		delete(st.IssueFieldValues, issueID)
		batch.Delete("issue_field_values", strconv.Itoa(issueID))
	}
	st.ProjectsV2.DeleteContentItemsBatch("Issue", issueIDs, batch)
	st.ProjectsV2.DeleteContentItemsBatch("PullRequest", prIDs, batch)
	threadIDs := make([]string, 0, len(issueIDs)+len(prIDs))
	for issueID := range issueIDs {
		threadIDs = append(threadIDs, NotificationThreadID("Issue", issueID))
	}
	for prID := range prIDs {
		threadIDs = append(threadIDs, NotificationThreadID("PullRequest", prID))
	}
	st.deleteNotificationThreadStateBatchLocked(batch, threadIDs)
	// Stage reaction-parent deletes into the same batch as the comment rows: a
	// crash mid-cascade must not drop reactions while comments survive
	// (STORE-001/002).
	commentReactionIDs := map[string]map[int]bool{}
	for id, c := range st.Comments {
		if (c.ParentType == "issue" && issueIDs[c.IssueID]) || (c.ParentType == "pull_request" && prIDs[c.IssueID]) {
			delete(st.Comments, id)
			key := CommentCountKey(c.ParentType, c.IssueID)
			delete(st.CommentCounts, key)
			delete(st.CommentsByParent, key) // whole parent is being deleted
			parentType := c.ParentType + "_comment"
			if commentReactionIDs[parentType] == nil {
				commentReactionIDs[parentType] = map[int]bool{}
			}
			commentReactionIDs[parentType][id] = true
			batch.Delete("comments", strconv.Itoa(id))
		}
	}
	for parentType, ids := range commentReactionIDs {
		st.Reactions.DeleteParentsBatch(parentType, ids, batch)
	}
	for id, e := range st.IssueEvents {
		if e.RepoID == repoID || (e.ParentType == "issue" && issueIDs[e.IssueID]) || (e.ParentType == "pull_request" && prIDs[e.IssueID]) {
			delete(st.IssueEvents, id)
			batch.Delete("issue_events", strconv.Itoa(id))
		}
	}
	for parentID, children := range st.SubIssueLists {
		if issueIDs[parentID] {
			for _, childID := range children {
				delete(st.SubIssueParent, childID)
			}
			delete(st.SubIssueLists, parentID)
			batch.Delete("sub_issues", strconv.Itoa(parentID))
			continue
		}
		kept := children[:0]
		changed := false
		for _, childID := range children {
			if issueIDs[childID] {
				delete(st.SubIssueParent, childID)
				changed = true
				continue
			}
			kept = append(kept, childID)
		}
		if !changed {
			continue
		}
		if len(kept) == 0 {
			delete(st.SubIssueLists, parentID)
			batch.Delete("sub_issues", strconv.Itoa(parentID))
		} else {
			st.SubIssueLists[parentID] = kept
			batch.Put("sub_issues", strconv.Itoa(parentID), kept)
		}
	}
	for childID, parentID := range st.SubIssueParent {
		if issueIDs[childID] || issueIDs[parentID] {
			delete(st.SubIssueParent, childID)
		}
	}
	for issueID, related := range st.IssueRelatesTo {
		if issueIDs[issueID] {
			delete(st.IssueRelatesTo, issueID)
			batch.Delete("issue_relates_to", strconv.Itoa(issueID))
			continue
		}
		kept := related[:0]
		for _, relatedID := range related {
			if !issueIDs[relatedID] {
				kept = append(kept, relatedID)
			}
		}
		switch {
		case len(kept) == len(related):
		case len(kept) == 0:
			delete(st.IssueRelatesTo, issueID)
			batch.Delete("issue_relates_to", strconv.Itoa(issueID))
		default:
			st.IssueRelatesTo[issueID] = kept
			batch.Put("issue_relates_to", strconv.Itoa(issueID), kept)
		}
	}
	for issueID, blockers := range st.IssueBlockedBy {
		if issueIDs[issueID] {
			delete(st.IssueBlockedBy, issueID)
			batch.Delete("issue_blocked_by", strconv.Itoa(issueID))
			st.pruneBlockedByAddedAtLocked(batch, issueID)
			continue
		}
		kept := blockers[:0]
		changed := false
		for _, blockerID := range blockers {
			if issueIDs[blockerID] {
				changed = true
				continue
			}
			kept = append(kept, blockerID)
		}
		if !changed {
			continue
		}
		if len(kept) == 0 {
			delete(st.IssueBlockedBy, issueID)
			batch.Delete("issue_blocked_by", strconv.Itoa(issueID))
		} else {
			st.IssueBlockedBy[issueID] = kept
			batch.Put("issue_blocked_by", strconv.Itoa(issueID), kept)
		}
		st.pruneBlockedByAddedAtLocked(batch, issueID)
	}
	for id, r := range st.PRReviews {
		if prIDs[r.PRID] {
			delete(st.PRReviews, id)
			batch.Delete("pr_reviews", strconv.Itoa(id))
		}
	}
	for prID := range prIDs {
		delete(st.PRReviewsByPR, prID)
		st.Reactions.DeleteParentsBatch("pull_request_comment", st.PRReviewComments.IDsForPR(prID), batch)
		st.PRReviewComments.DeleteForPRBatch(prID, batch)
	}
	st.Reactions.DeleteParentsBatch("issue", issueIDs, batch)
	st.Reactions.DeleteParentsBatch("pull_request", prIDs, batch)
}

// ListForks returns repos forked from sourceRepoID, sorted/paged per opts.
func (st *Store) ListForks(sourceRepoID int, opts RepoListOptions) []*Repo {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	var repos []*Repo
	for _, r := range st.Repos {
		if r.Fork && (r.ParentID == sourceRepoID || r.SourceID == sourceRepoID) {
			repos = append(repos, r)
		}
	}
	return snapshotRepos(filterSortPaginateRepos(repos, opts))
}

// CountForks counts repos forked from sourceRepoID.
func (st *Store) CountForks(sourceRepoID int) int {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	n := 0
	for _, r := range st.Repos {
		if r.Fork && (r.ParentID == sourceRepoID || r.SourceID == sourceRepoID) {
			n++
		}
	}
	return n
}

func (st *Store) ListReposByOwner(login string) []*Repo {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	prefix := login + "/"
	var repos []*Repo
	for k, r := range st.ReposByName {
		if strings.HasPrefix(k, prefix) {
			repos = append(repos, r)
		}
	}
	return snapshotRepos(repos)
}

// RepoListOptions controls filtering, sorting and pagination for repo list
// endpoints. A zero value applies GitHub's defaults. Set NoPaginate when the
// caller will paginate itself (e.g. REST handlers use paginateAndLink).
type RepoListOptions struct {
	Type        string // org: all/public/private/forks/sources/member; user: all/owner/member
	Visibility  string // all/public/private
	Affiliation string // owner,collaborator,organization_member
	Sort        string // created/updated/pushed/full_name
	Direction   string // asc/desc
	PerPage     int
	Page        int
	NoPaginate  bool
}

func (o RepoListOptions) normalize() RepoListOptions {
	if !o.NoPaginate {
		if o.PerPage <= 0 {
			o.PerPage = 30
		}
		if o.PerPage > 100 {
			o.PerPage = 100
		}
		if o.Page <= 0 {
			o.Page = 1
		}
	}
	if o.Sort == "" {
		o.Sort = "created"
	}
	if o.Direction == "" {
		if o.Sort == "full_name" {
			o.Direction = "asc"
		} else {
			o.Direction = "desc"
		}
	}
	return o
}

// ListReposForOrg returns repos owned by an organization, filtered/sorted/paged.
func (st *Store) ListReposForOrg(org string, opts RepoListOptions) []*Repo {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	prefix := org + "/"
	var repos []*Repo
	for k, r := range st.ReposByName {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if r.OwnerType != "Organization" {
			continue
		}
		repos = append(repos, r)
	}
	return snapshotRepos(filterSortPaginateRepos(repos, opts))
}

// ListReposForUser returns public repos owned by a user, filtered/sorted/paged.
func (st *Store) ListReposForUser(user *User, opts RepoListOptions) []*Repo {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	prefix := user.Login + "/"
	var repos []*Repo
	for k, r := range st.ReposByName {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if r.OwnerType != "User" {
			continue
		}
		if r.Private {
			continue
		}
		repos = append(repos, r)
	}
	return snapshotRepos(filterSortPaginateRepos(repos, opts))
}

// ListReposForAuthUser returns repos the authenticated user can access.
// Affiliation controls owner/collaborator/org-member inclusion.
func (st *Store) ListReposForAuthUser(user *User, opts RepoListOptions) []*Repo {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	affiliation := opts.Affiliation
	if affiliation == "" {
		affiliation = "owner,collaborator,organization_member"
	}
	includeOwner := strings.Contains(affiliation, "owner")
	includeCollab := strings.Contains(affiliation, "collaborator")
	includeOrgMember := strings.Contains(affiliation, "organization_member")

	seen := make(map[int]bool)
	var repos []*Repo

	// owner affiliation
	if includeOwner {
		prefix := user.Login + "/"
		for k, r := range st.ReposByName {
			if !strings.HasPrefix(k, prefix) {
				continue
			}
			if r.OwnerType != "User" {
				continue
			}
			if seen[r.ID] {
				continue
			}
			seen[r.ID] = true
			repos = append(repos, r)
		}
	}

	// collaborator affiliation: repositories where the user has been added as
	// a collaborator.
	if includeCollab {
		for fullName, perms := range st.RepoCollaborators {
			if _, ok := perms[user.Login]; !ok {
				continue
			}
			repo := st.ReposByName[fullName]
			if repo == nil || seen[repo.ID] {
				continue
			}
			seen[repo.ID] = true
			repos = append(repos, repo)
		}
	}

	// organization_member affiliation: every repository owned by an org the
	// user is a member of.
	if includeOrgMember {
		for _, org := range st.Orgs {
			if st.Memberships[MembershipKey(org.Login, user.ID)] == nil {
				continue
			}
			prefix := org.Login + "/"
			for k, r := range st.ReposByName {
				if !strings.HasPrefix(k, prefix) {
					continue
				}
				if seen[r.ID] {
					continue
				}
				seen[r.ID] = true
				repos = append(repos, r)
			}
		}
	}

	return snapshotRepos(filterSortPaginateRepos(repos, opts))
}

func filterSortPaginateRepos(repos []*Repo, opts RepoListOptions) []*Repo {
	repos = FilterSortRepos(repos, opts)
	if opts.NoPaginate {
		return repos
	}

	opts = opts.normalize()

	// paginate
	start := (opts.Page - 1) * opts.PerPage
	if start > len(repos) {
		return []*Repo{}
	}
	end := start + opts.PerPage
	if end > len(repos) {
		end = len(repos)
	}
	return repos[start:end]
}

// FilterSortRepos applies filtering and sorting without pagination.
func FilterSortRepos(repos []*Repo, opts RepoListOptions) []*Repo {
	opts = opts.normalize()

	// visibility filter
	switch opts.Visibility {
	case "public":
		filtered := repos[:0]
		for _, r := range repos {
			if !r.Private {
				filtered = append(filtered, r)
			}
		}
		repos = filtered
	case "private":
		filtered := repos[:0]
		for _, r := range repos {
			if r.Private {
				filtered = append(filtered, r)
			}
		}
		repos = filtered
	}

	// type filter
	switch opts.Type {
	case "public":
		filtered := repos[:0]
		for _, r := range repos {
			if !r.Private {
				filtered = append(filtered, r)
			}
		}
		repos = filtered
	case "private":
		filtered := repos[:0]
		for _, r := range repos {
			if r.Private {
				filtered = append(filtered, r)
			}
		}
		repos = filtered
	case "forks":
		filtered := repos[:0]
		for _, r := range repos {
			if r.Fork {
				filtered = append(filtered, r)
			}
		}
		repos = filtered
	case "sources":
		filtered := repos[:0]
		for _, r := range repos {
			if !r.Fork {
				filtered = append(filtered, r)
			}
		}
		repos = filtered
	case "owner":
		// For user endpoints this means repos owned by the user; auth user
		// endpoints use affiliation instead. Keep all repos already scoped.
	case "member":
		// bleephub does not model team-based repo membership; empty.
		repos = repos[:0]
	}

	// sort
	sort.SliceStable(repos, func(i, j int) bool {
		var less bool
		switch opts.Sort {
		case "updated":
			less = repos[i].UpdatedAt.Before(repos[j].UpdatedAt)
		case "pushed":
			less = repos[i].PushedAt.Before(repos[j].PushedAt)
		case "full_name":
			less = repos[i].FullName < repos[j].FullName
		case "stargazers": // forks endpoint: stargazers/watchers both order by star count
			less = repos[i].StargazersCount < repos[j].StargazersCount
		default: // "created"
			less = repos[i].CreatedAt.Before(repos[j].CreatedAt)
		}
		if opts.Direction == "asc" {
			return less
		}
		return !less
	})

	return repos
}

func (st *Store) GetGitStorage(owner, name string) gitStorage.Storer {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	// Resolve a case-variant clone URL to the canonical key, matching GitHub's
	// case-insensitive git transport.
	return st.GitStorages[st.canonicalRepoKeyLocked(owner+"/"+name)]
}

// RepoWithGitStorage takes the repository metadata and storage from the same
// store snapshot so callers can authorize the repository they will read.
func (st *Store) RepoWithGitStorage(owner, name string) (*Repo, gitStorage.Storer) {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		return nil, nil
	}
	return cloneRepo(repo), st.GitStorages[repo.FullName]
}

// GitReadTargetCurrent verifies that a read still belongs to the same storage
// and visibility. Path-backed storage can outlive a rename or name reuse.
func (st *Store) GitReadTargetCurrent(owner, name string, repo *Repo, stor gitStorage.Storer) bool {
	if repo == nil || !reflect.ValueOf(stor).Comparable() {
		return false
	}
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	current := st.RepoByNameLocked(owner + "/" + name)
	return current != nil && current.ID == repo.ID &&
		current.Private == repo.Private && current.Visibility == repo.Visibility &&
		st.GitStorages[current.FullName] == stor
}

func (st *Store) GitStorageForRepoID(repoID int) (gitStorage.Storer, string) {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	repo := st.Repos[repoID]
	if repo == nil {
		return nil, ""
	}
	return st.GitStorages[repo.FullName], repo.FullName
}

// RepoSize returns the git storage size in kilobytes (GitHub's `size` unit).
// In-memory and S3-backed storage report 0 (S3 until a list-objects sum lands).
func (st *Store) RepoSize(fullName string) int64 {
	if gitbackend.GitStorageIsObjectStore() {
		return 0
	}
	gitDir := gitbackend.GitDataDir()
	if gitDir == "" {
		return 0
	}
	repoDir, err := gitstore.RepoGitDirPath(gitDir, fullName)
	if err != nil {
		return 0
	}
	var total int64
	_ = filepath.Walk(repoDir, func(_ string, info os.FileInfo, _ error) error {
		if info != nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total / 1024
}

// RepoPermission is the access level a collaborator has on a repo.
type RepoPermission string

const (
	RepoPermPull  RepoPermission = "pull"
	RepoPermPush  RepoPermission = "push"
	RepoPermAdmin RepoPermission = "admin"
)

// AddRepoCollaborator grants login the given permission (pull/push/admin) on
// the repo. Returns true when both repo and user exist.
func (st *Store) AddRepoCollaborator(owner, name, login, permission string) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		return false
	}
	u := st.UserByLoginLocked(login)
	if u == nil {
		return false
	}
	// Key the grant by canonical name so the permission lattice (rbac.go) finds
	// it regardless of request casing.
	fullName := repo.FullName
	perm := normalizeRepoPermission(permission)
	if st.RepoCollaborators[fullName] == nil {
		st.RepoCollaborators[fullName] = map[string]string{}
	}
	st.RepoCollaborators[fullName][u.Login] = perm
	repo.UpdatedAt = st.CurrentTime()
	// One transaction: collaborator set and repo updated_at must not disagree.
	batch := NewPersistBatch(st.Persist)
	batch.Put("repo_collaborators", fullName, st.RepoCollaborators[fullName])
	batch.Put("repos", strconv.Itoa(repo.ID), repo)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "repo_collaborators", Err: err})
	}
	return true
}

// RemoveRepoCollaborator removes a collaborator, returning true if one was.
func (st *Store) RemoveRepoCollaborator(owner, name, login string) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		return false
	}
	fullName := repo.FullName
	if u := st.UserByLoginLocked(login); u != nil {
		login = u.Login
	}
	if st.RepoCollaborators[fullName] == nil {
		return false
	}
	if _, ok := st.RepoCollaborators[fullName][login]; !ok {
		return false
	}
	delete(st.RepoCollaborators[fullName], login)
	repo.UpdatedAt = st.CurrentTime()
	// One transaction: collaborator set and repo updated_at must not disagree.
	batch := NewPersistBatch(st.Persist)
	batch.Put("repo_collaborators", fullName, st.RepoCollaborators[fullName])
	batch.Put("repos", strconv.Itoa(repo.ID), repo)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "repo_collaborators", Err: err})
	}
	return true
}

// GetRepoCollaboratorPermission returns the collaborator's permission, or "".
func (st *Store) GetRepoCollaboratorPermission(owner, name, login string) string {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	fullName := owner + "/" + name
	if repo := st.RepoByNameLocked(fullName); repo != nil {
		fullName = repo.FullName
	}
	if u := st.UserByLoginLocked(login); u != nil {
		login = u.Login
	}
	if st.RepoCollaborators[fullName] == nil {
		return ""
	}
	return st.RepoCollaborators[fullName][login]
}

// ListRepoCollaborators returns the collaborators of a repo.
func (st *Store) ListRepoCollaborators(owner, name string) map[string]string {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	fullName := owner + "/" + name
	if repo := st.RepoByNameLocked(fullName); repo != nil {
		fullName = repo.FullName
	}
	out := make(map[string]string, len(st.RepoCollaborators[fullName]))
	for k, v := range st.RepoCollaborators[fullName] {
		out[k] = v
	}
	return out
}

func normalizeRepoPermission(p string) string {
	switch strings.ToLower(p) {
	case "admin":
		return "admin"
	case "maintain":
		return "maintain"
	case "push", "write":
		return "push"
	case "triage":
		return "triage"
	case "triage_plus", "moderate":
		return "triage_plus"
	case "pull", "read", "":
		return "pull"
	default:
		return "pull"
	}
}

// StarRepo stars the repo for userID, idempotently. Returns true if newly added.
func (st *Store) StarRepo(userID int, owner, name string) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		return false
	}
	fullName := repo.FullName
	user, ok := st.Users[userID]
	if !ok {
		return false
	}
	if repo.Stargazers == nil {
		repo.Stargazers = map[int]time.Time{}
	}
	if user.StarredRepos == nil {
		user.StarredRepos = map[string]time.Time{}
	}
	if _, already := repo.Stargazers[userID]; already {
		return false
	}
	// One shared instant per (repo, user) backs both sides' starredAt, so the
	// GraphQL edge and REST star media type can never disagree.
	now := st.CurrentTime()
	repo.Stargazers[userID] = now
	repo.StargazersCount = len(repo.Stargazers)
	repo.UpdatedAt = now
	user.StarredRepos[fullName] = now
	user.UpdatedAt = now
	// One transaction: stargazer count and the user's starred list must agree.
	batch := NewPersistBatch(st.Persist)
	batch.Put("repos", strconv.Itoa(repo.ID), repo)
	batch.Put("users", strconv.Itoa(user.ID), user)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "repos", Err: err})
	}
	return true
}

// UnstarRepo unstars the repo for userID, returning true if a star was removed.
func (st *Store) UnstarRepo(userID int, owner, name string) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		return false
	}
	fullName := repo.FullName
	user, ok := st.Users[userID]
	if !ok {
		return false
	}
	if _, starred := repo.Stargazers[userID]; !starred {
		return false
	}
	delete(repo.Stargazers, userID)
	repo.StargazersCount = len(repo.Stargazers)
	repo.UpdatedAt = st.CurrentTime()
	if user.StarredRepos != nil {
		delete(user.StarredRepos, fullName)
	}
	user.UpdatedAt = st.CurrentTime()
	// One transaction: stargazer count and the user's starred list must agree.
	batch := NewPersistBatch(st.Persist)
	batch.Put("repos", strconv.Itoa(repo.ID), repo)
	batch.Put("users", strconv.Itoa(user.ID), user)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "repos", Err: err})
	}
	return true
}

// IsRepoStarredBy reports whether userID has starred the repo.
func (st *Store) IsRepoStarredBy(userID int, owner, name string) bool {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		return false
	}
	_, starred := repo.Stargazers[userID]
	return starred
}

// ListRepoStargazers returns the user IDs who starred the repo, sorted
// ascending.
func (st *Store) ListRepoStargazers(owner, name string) []int {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil || repo.Stargazers == nil {
		return nil
	}
	out := make([]int, 0, len(repo.Stargazers))
	for id := range repo.Stargazers {
		out = append(out, id)
	}
	sort.Ints(out)
	return out
}

// ListStarredRepos returns the full names of repos starred by userID.
func (st *Store) ListStarredRepos(userID int) []string {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	user, ok := st.Users[userID]
	if !ok || user.StarredRepos == nil {
		return nil
	}
	out := make([]string, 0, len(user.StarredRepos))
	for name := range user.StarredRepos {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// RepoStargazersAt returns a detached copy of the stargazers with the instant
// each starred, backing starredAt. Empty when the repo is unknown.
func (st *Store) RepoStargazersAt(owner, name string) map[int]time.Time {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		return nil
	}
	out := make(map[int]time.Time, len(repo.Stargazers))
	for id, at := range repo.Stargazers {
		out[id] = at
	}
	return out
}

// StarredReposAt returns a detached copy of the repos userID has starred with
// the instant each was starred, backing the non-null starredAt of the GraphQL
// StarredRepository edge.
func (st *Store) StarredReposAt(userID int) map[string]time.Time {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	user, ok := st.Users[userID]
	if !ok {
		return nil
	}
	out := make(map[string]time.Time, len(user.StarredRepos))
	for name, at := range user.StarredRepos {
		out[name] = at
	}
	return out
}

// RepoDeployKey represents a deploy key configured on a repository.
type RepoDeployKey struct {
	ID        int       `json:"id"`
	NodeID    string    `json:"node_id"`
	RepoID    int       `json:"repo_id"`
	Title     string    `json:"title"`
	Key       string    `json:"key"`
	ReadOnly  bool      `json:"read_only"`
	Verified  bool      `json:"verified"`
	CreatedAt time.Time `json:"created_at"`
}

// ListRepoDeployKeys returns deploy keys for a repo, sorted by ID.
func (st *Store) ListRepoDeployKeys(repoID int) []*RepoDeployKey {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	repo := st.Repos[repoID]
	if repo == nil {
		return nil
	}
	keys := st.RepoDeployKeys[repo.FullName]
	out := make([]*RepoDeployKey, 0, len(keys))
	for _, k := range keys {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return snapshotSlice(out)
}

// GetRepoDeployKey returns a deploy key by ID.
func (st *Store) GetRepoDeployKey(id int) *RepoDeployKey {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	for _, keys := range st.RepoDeployKeys {
		if k := keys[id]; k != nil {
			return k
		}
	}
	return nil
}

// CreateRepoDeployKey adds a deploy key to a repo.
func (st *Store) CreateRepoDeployKey(repoID int, title, key string, readOnly bool) *RepoDeployKey {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	repo := st.Repos[repoID]
	if repo == nil {
		return nil
	}
	if st.RepoDeployKeys[repo.FullName] == nil {
		st.RepoDeployKeys[repo.FullName] = map[int]*RepoDeployKey{}
	}
	k := &RepoDeployKey{
		ID:        st.NextDeployKeyID,
		NodeID:    fmt.Sprintf("RkEAxNNa%07d", st.NextDeployKeyID),
		RepoID:    repoID,
		Title:     title,
		Key:       key,
		ReadOnly:  readOnly,
		Verified:  true,
		CreatedAt: st.CurrentTime(),
	}
	st.RepoDeployKeys[repo.FullName][k.ID] = k
	st.NextDeployKeyID++
	repo.UpdatedAt = st.CurrentTime()
	// One transaction: deploy-key set and repo updated_at must not disagree.
	batch := NewPersistBatch(st.Persist)
	batch.Put("repo_deploy_keys", repo.FullName, st.RepoDeployKeys[repo.FullName])
	batch.Put("repos", strconv.Itoa(repo.ID), repo)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "repo_deploy_keys", Err: err})
	}
	return k
}

// DeleteRepoDeployKey removes a deploy key by ID.
func (st *Store) DeleteRepoDeployKey(id int) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	for repoKey, keys := range st.RepoDeployKeys {
		if k := keys[id]; k != nil {
			delete(keys, id)
			// One transaction: deploy-key set and repo updated_at must not disagree.
			batch := NewPersistBatch(st.Persist)
			if repo := st.Repos[k.RepoID]; repo != nil {
				repo.UpdatedAt = st.CurrentTime()
				batch.Put("repos", strconv.Itoa(repo.ID), repo)
			}
			batch.Put("repo_deploy_keys", repoKey, st.RepoDeployKeys[repoKey])
			if err := batch.Commit(); err != nil {
				panic(&PersistenceFailure{Op: "batch", Bucket: "repo_deploy_keys", Err: err})
			}
			return true
		}
	}
	return false
}

// RepoSubscription records a user's watch subscription for a repo.
type RepoSubscription struct {
	UserID     int       `json:"user_id"`
	RepoID     int       `json:"repo_id"`
	Subscribed bool      `json:"subscribed"`
	Ignored    bool      `json:"ignored"`
	CreatedAt  time.Time `json:"created_at"`
}

func RepoSubscriptionKey(userID, repoID int) string {
	return strconv.Itoa(userID) + ":" + strconv.Itoa(repoID)
}

// SetRepoSubscription creates or updates a subscription. `ignored` mutes all
// repo notifications (github's watch "ignore") independently of `subscribed`.
func (st *Store) SetRepoSubscription(userID int, repoID int, subscribed, ignored bool) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	if st.Repos[repoID] == nil {
		return false
	}
	// subscribed and ignored are mutually exclusive on GitHub: ignoring a repo
	// (blocking all its notifications) clears the subscription, so ignored wins.
	if ignored {
		subscribed = false
	}
	key := RepoSubscriptionKey(userID, repoID)
	sub := &RepoSubscription{
		UserID:     userID,
		RepoID:     repoID,
		Subscribed: subscribed,
		Ignored:    ignored,
		CreatedAt:  st.CurrentTime(),
	}
	if existing := st.RepoSubscriptions[key]; existing != nil {
		sub.CreatedAt = existing.CreatedAt
	}
	st.RepoSubscriptions[key] = sub
	if st.Persist != nil {
		st.Persist.MustPut("repo_subscriptions", key, sub)
	}
	return true
}

// DeleteRepoSubscription removes a subscription.
func (st *Store) DeleteRepoSubscription(userID int, repoID int) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	key := RepoSubscriptionKey(userID, repoID)
	if st.RepoSubscriptions[key] == nil {
		return false
	}
	delete(st.RepoSubscriptions, key)
	if st.Persist != nil {
		st.Persist.MustDelete("repo_subscriptions", key)
	}
	return true
}

// GetRepoSubscription returns a subscription or nil.
func (st *Store) GetRepoSubscription(userID int, repoID int) *RepoSubscription {
	st.Mu.RLock()
	defer st.Mu.RUnlock()

	// Return a detached copy to stay safe against a future in-place writer
	// (STORE-021); the struct has no reference fields.
	sub := st.RepoSubscriptions[RepoSubscriptionKey(userID, repoID)]
	if sub == nil {
		return nil
	}
	clone := *sub
	return &clone
}

// ListRepoSubscriptionsForUser returns the repositories subscribed by userID.
func (st *Store) ListRepoSubscriptionsForUser(userID int) []*Repo {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	out := make([]*Repo, 0)
	for key, sub := range st.RepoSubscriptions {
		if sub == nil || sub.UserID != userID || !sub.Subscribed {
			continue
		}
		parts := strings.SplitN(key, ":", 2)
		if len(parts) != 2 {
			continue
		}
		repoID, _ := strconv.Atoi(parts[1])
		if repo := st.Repos[repoID]; repo != nil {
			out = append(out, repo)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return snapshotRepos(out)
}

// TransferRepo transfers a repo to a new owner account, returning true on
// success.
func (st *Store) TransferRepo(owner, name, newOwner string) bool {
	if newOwner == "" {
		return false
	}
	release, err := st.BeginRepoOwnerMutation(owner, newOwner)
	if err != nil {
		st.Logger.Warn().Err(err).Str("owner", owner).Str("target", newOwner).Msg("reserve repository owners for transfer")
		return false
	}
	defer release()
	if st.renameNeedsSlowMove() {
		return st.moveObjectStoreRepo(owner, name, newOwner, "")
	}
	st.Mu.Lock()
	defer st.Mu.Unlock()

	// Resolve and re-key on canonical names; a raw comparison would treat "Admin"
	// and "admin" as different owners and let a transfer move a repo onto itself.
	repo := st.RepoByNameLocked(owner + "/" + name)
	if repo == nil {
		return false
	}
	oldFull := repo.FullName

	canonicalNewOwner, newOwnerUser, newOwnerOrg := st.repoTransferOwnerLocked(newOwner)
	if canonicalNewOwner == "" {
		return false
	}
	newFull := canonicalNewOwner + "/" + repo.Name
	if oldFull == newFull {
		return true
	}
	if conflict := st.RepoByNameLocked(newFull); conflict != nil && conflict != repo ||
		st.repoNameReservedLocked(newFull) || st.repoNameReservedLocked(oldFull) {
		return false
	}

	if err := moveRepoGitStorage(oldFull, newFull); err != nil {
		st.Logger.Error().Str("from", oldFull).Str("to", newFull).Err(err).Msg("transfer repo failed")
		return false
	}
	stor := st.GitStorages[oldFull]
	if stor != nil && repoGitStorageIsPathBound() {
		reopened, err := gitbackend.OpenOrInitGitStorage(context.Background(), newFull)
		if err != nil {
			st.Logger.Error().Str("from", oldFull).Str("to", newFull).Err(errors.Join(err, moveRepoGitStorage(newFull, oldFull))).Msg("transfer repo: reopen git storage failed")
			return false
		}
		stor = reopened
	}

	repo.FullName = newFull
	repo.UpdatedAt = st.CurrentTime()
	setRepoTransferOwner(repo, newOwnerUser, newOwnerOrg)

	st.ReposByName[newFull] = repo
	st.IndexRepoNameLocked(newFull)
	delete(st.ReposByName, oldFull)
	st.UnindexRepoNameLocked(oldFull)
	st.recordRepoRedirectLocked(oldFull, newFull, repo.ID)

	if stor != nil {
		st.GitStorages[newFull] = stor
		delete(st.GitStorages, oldFull)
		st.RekeyWikiGitStorage(oldFull, newFull)
	}

	// Re-key the repos row and every subresource bucket in one transaction, so a
	// crash can't leave the repo split across its old and new names.
	batch := NewPersistBatch(st.Persist)
	batch.Put("repos", strconv.Itoa(repo.ID), repo)
	st.moveRepoKeyLocked(batch, oldFull, newFull)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "repos", Err: err})
	}
	return true
}

func (st *Store) repoTransferOwnerLocked(login string) (string, *User, *Org) {
	if user := st.UserByLoginLocked(login); user != nil {
		return user.Login, user, nil
	}
	if org := st.OrgByLoginLocked(login); org != nil {
		return org.Login, nil, org
	}
	return "", nil, nil
}

func setRepoTransferOwner(repo *Repo, user *User, org *Org) {
	if user != nil {
		repo.OwnerType, repo.OwnerID, repo.Owner = "User", user.ID, user
	} else if org != nil {
		repo.OwnerType, repo.OwnerID, repo.Owner = "Organization", org.ID, nil
	}
}

// moveRepoKeyLocked re-keys every in-memory map keyed by repo full name from
// oldFull to newFull, staging the durable re-keys into batch so the whole move
// commits in one transaction. Caller holds st.Mu.
func (st *Store) moveRepoKeyLocked(batch *PersistBatch, oldFull, newFull string) {
	st.moveNotificationRepoKeyBatchLocked(batch, oldFull, newFull)
	st.moveSecretScanningCustomPatternsLocked(batch, "repo:"+oldFull, "repo:"+newFull)
	// External property values are keyed by repository ID and survive a
	// rename; a transfer leaves the organization whose installations wrote them.
	oldOwner, _, _ := strings.Cut(oldFull, "/")
	newOwner, _, _ := strings.Cut(newFull, "/")
	if !strings.EqualFold(oldOwner, newOwner) {
		repo := st.RepoByNameLocked(newFull)
		if repo == nil {
			repo = st.RepoByNameLocked(oldFull)
		}
		if repo != nil {
			st.dropRepoExternalPropertyValuesLocked(batch, oldOwner, repo.ID)
		}
	}
	if v := st.RepoSecrets[oldFull]; v != nil {
		st.RepoSecrets[newFull] = v
		delete(st.RepoSecrets, oldFull)
		if st.Persist != nil {
			batch.Put("repo_secrets", newFull, v)
			batch.Delete("repo_secrets", oldFull)
		}
	}
	if v := st.RepoVariables[oldFull]; v != nil {
		st.RepoVariables[newFull] = v
		delete(st.RepoVariables, oldFull)
		if st.Persist != nil {
			batch.Put("repo_variables", newFull, v)
			batch.Delete("repo_variables", oldFull)
		}
	}
	if v := st.RepoCollaborators[oldFull]; v != nil {
		st.RepoCollaborators[newFull] = v
		delete(st.RepoCollaborators, oldFull)
		if st.Persist != nil {
			batch.Put("repo_collaborators", newFull, v)
			batch.Delete("repo_collaborators", oldFull)
		}
	}
	for _, team := range st.Teams {
		changed := false
		for i, repoName := range team.RepoNames {
			if repoName == oldFull {
				team.RepoNames[i] = newFull
				changed = true
			}
		}
		if team.RepoPermissions != nil {
			if perm, ok := team.RepoPermissions[oldFull]; ok {
				team.RepoPermissions[newFull] = perm
				delete(team.RepoPermissions, oldFull)
				changed = true
			}
		}
		if changed {
			team.UpdatedAt = st.CurrentTime()
			if st.Persist != nil {
				batch.Put("teams", strconv.Itoa(team.ID), team)
			}
		}
	}
	for _, rec := range st.ArtifactStorageRecords {
		if rec.GitHubRepository == oldFull {
			rec.GitHubRepository = newFull
			rec.UpdatedAt = st.CurrentTime()
			if st.Persist != nil {
				batch.Put("artifact_storage_records", strconv.Itoa(rec.ID), rec)
			}
		}
	}
	for _, rec := range st.ArtifactDeploymentRecords {
		if rec.GitHubRepository == oldFull {
			rec.GitHubRepository = newFull
			rec.UpdatedAt = st.CurrentTime()
			if st.Persist != nil {
				batch.Put("artifact_deployment_records", strconv.Itoa(rec.ID), rec)
			}
		}
	}
	if v := st.Hooks[oldFull]; v != nil {
		st.Hooks[newFull] = v
		delete(st.Hooks, oldFull)
		if st.Persist != nil {
			batch.Put("hooks", newFull, v)
			batch.Delete("hooks", oldFull)
		}
	}
	if v := st.CheckSuitePrefs[oldFull]; v != nil {
		st.CheckSuitePrefs[newFull] = v
		delete(st.CheckSuitePrefs, oldFull)
		if st.Persist != nil {
			batch.Put("check_suite_prefs", newFull, v)
			batch.Delete("check_suite_prefs", oldFull)
		}
	}
	for _, suite := range st.CheckSuites {
		if suite.RepoKey == oldFull {
			suite.RepoKey = newFull
			if st.Persist != nil {
				batch.Put("check_suites", strconv.FormatInt(suite.ID, 10), suite)
			}
		}
	}
	for _, run := range st.CheckRuns {
		if run.RepoKey == oldFull {
			run.RepoKey = newFull
			if st.Persist != nil {
				batch.Put("check_runs", strconv.FormatInt(run.ID, 10), run)
			}
		}
	}
	for _, wf := range st.Workflows {
		if wf.RepoFullName == oldFull {
			wf.RepoFullName = newFull
			batch.Put("workflows", wf.ID, wf)
		}
	}
	for runID, attempts := range st.WorkflowAttempts {
		changed := false
		for _, wf := range attempts {
			if wf.RepoFullName == oldFull {
				wf.RepoFullName = newFull
				changed = true
			}
		}
		if changed {
			if len(attempts) == 0 {
				batch.Delete("workflow_attempts", strconv.Itoa(runID))
			} else {
				batch.Put("workflow_attempts", strconv.Itoa(runID), attempts)
			}
		}
	}
	st.CommitStatuses.moveRepoKeyBatch(oldFull, newFull, batch)
	if v := st.RepoAutolinks[oldFull]; v != nil {
		for _, a := range v {
			a.RepoKey = newFull
		}
		st.RepoAutolinks[newFull] = v
		delete(st.RepoAutolinks, oldFull)
		if st.Persist != nil {
			batch.Put("repo_autolinks", newFull, v)
			batch.Delete("repo_autolinks", oldFull)
		}
	}
	if v := st.LFSObjects[oldFull]; v != nil {
		st.LFSObjects[newFull] = v
		delete(st.LFSObjects, oldFull)
		if st.Persist != nil {
			batch.Put("lfs_objects", newFull, v)
			batch.Delete("lfs_objects", oldFull)
		}
	}
	if v := st.LFSLocks[oldFull]; v != nil {
		for _, lock := range v {
			lock.RepoKey = newFull
		}
		st.LFSLocks[newFull] = v
		delete(st.LFSLocks, oldFull)
		if st.Persist != nil {
			batch.Put("lfs_locks", newFull, v)
			batch.Delete("lfs_locks", oldFull)
		}
	}
	if v := st.RepoInvitations[oldFull]; v != nil {
		for _, inv := range v {
			inv.RepoKey = newFull
		}
		st.RepoInvitations[newFull] = v
		delete(st.RepoInvitations, oldFull)
		if st.Persist != nil {
			batch.Put("repo_invitations", newFull, v)
			batch.Delete("repo_invitations", oldFull)
		}
	}
	if v := st.RepoDeployKeys[oldFull]; v != nil {
		st.RepoDeployKeys[newFull] = v
		delete(st.RepoDeployKeys, oldFull)
		if st.Persist != nil {
			batch.Put("repo_deploy_keys", newFull, v)
			batch.Delete("repo_deploy_keys", oldFull)
		}
	}
	if v := st.SecretScanningAlertsByRepo[oldFull]; v != nil {
		st.SecretScanningAlertsByRepo[newFull] = v
		for _, alert := range v {
			alert.RepoKey = newFull
			if st.Persist != nil {
				batch.Put("secret_scanning_alerts", strconv.Itoa(alert.ID), alert)
			}
		}
		delete(st.SecretScanningAlertsByRepo, oldFull)
	}
	if v := st.SecretScanningNextNumber[oldFull]; v != 0 {
		st.SecretScanningNextNumber[newFull] = v
		delete(st.SecretScanningNextNumber, oldFull)
	}
	if v := st.CodeScanningAlertsByRepo[oldFull]; v != nil {
		st.CodeScanningAlertsByRepo[newFull] = v
		for _, alert := range v {
			alert.RepoKey = newFull
			if st.Persist != nil {
				batch.Put("code_scanning_alerts", strconv.Itoa(alert.ID), alert)
			}
		}
		delete(st.CodeScanningAlertsByRepo, oldFull)
		if st.Persist != nil {
			batch.Delete("code_scanning_alerts", oldFull)
		}
	}
	if v := st.CodeScanningNextNumber[oldFull]; v != 0 {
		st.CodeScanningNextNumber[newFull] = v
		delete(st.CodeScanningNextNumber, oldFull)
	}
	if v := st.CodeScanningAnalysesByRepo[oldFull]; v != nil {
		st.CodeScanningAnalysesByRepo[newFull] = v
		for _, a := range v {
			a.RepoKey = newFull
			if st.Persist != nil {
				batch.Put("code_scanning_analyses", strconv.Itoa(a.ID), a)
			}
		}
		delete(st.CodeScanningAnalysesByRepo, oldFull)
		if st.Persist != nil {
			batch.Delete("code_scanning_analyses", oldFull)
		}
	}
	if v := st.DependabotAlertsByRepo[oldFull]; v != nil {
		st.DependabotAlertsByRepo[newFull] = v
		for _, alert := range v {
			alert.RepoKey = newFull
			if st.Persist != nil {
				batch.Put("dependabot_alerts", strconv.Itoa(alert.ID), alert)
			}
		}
		delete(st.DependabotAlertsByRepo, oldFull)
		if st.Persist != nil {
			batch.Delete("dependabot_alerts", oldFull)
		}
	}
	if v := st.DependabotNextNumber[oldFull]; v != 0 {
		st.DependabotNextNumber[newFull] = v
		delete(st.DependabotNextNumber, oldFull)
	}
	if v := st.DependabotSecrets[oldFull]; v != nil {
		st.DependabotSecrets[newFull] = v
		delete(st.DependabotSecrets, oldFull)
		if st.Persist != nil {
			batch.Put("dependabot_secrets", newFull, v)
			batch.Delete("dependabot_secrets", oldFull)
		}
	}
	if v := st.CodeScanningDefaultSetups[oldFull]; v != nil {
		v.RepoKey = newFull
		st.CodeScanningDefaultSetups[newFull] = v
		delete(st.CodeScanningDefaultSetups, oldFull)
		if st.Persist != nil {
			batch.Put("code_scanning_default_setups", newFull, v)
			batch.Delete("code_scanning_default_setups", oldFull)
		}
	}
	if v := st.CodeQualitySetups[oldFull]; v != nil {
		v.RepoFullName = newFull
		st.CodeQualitySetups[newFull] = v
		delete(st.CodeQualitySetups, oldFull)
		if st.Persist != nil {
			batch.Put("code_quality_setups", newFull, v)
			batch.Delete("code_quality_setups", oldFull)
		}
	}
	if v := st.RepoCustomPropertyValues[oldFull]; v != nil {
		st.RepoCustomPropertyValues[newFull] = v
		delete(st.RepoCustomPropertyValues, oldFull)
		if st.Persist != nil {
			batch.Put("repo_custom_property_values", newFull, v)
			batch.Delete("repo_custom_property_values", oldFull)
		}
	}
	if enabled, ok := st.RepoImmutableReleases[oldFull]; ok {
		st.RepoImmutableReleases[newFull] = enabled
		delete(st.RepoImmutableReleases, oldFull)
		if st.Persist != nil {
			batch.Put("repo_immutable_releases", newFull, enabled)
			batch.Delete("repo_immutable_releases", oldFull)
		}
	}
	if v := st.AgentsRepoSecrets[oldFull]; v != nil {
		st.AgentsRepoSecrets[newFull] = v
		delete(st.AgentsRepoSecrets, oldFull)
		if st.Persist != nil {
			batch.Put("agents_repo_secrets", newFull, v)
			batch.Delete("agents_repo_secrets", oldFull)
		}
	}
	if v := st.AgentsRepoVariables[oldFull]; v != nil {
		st.AgentsRepoVariables[newFull] = v
		delete(st.AgentsRepoVariables, oldFull)
		if st.Persist != nil {
			batch.Put("agents_repo_variables", newFull, v)
			batch.Delete("agents_repo_variables", oldFull)
		}
	}
	if v := st.SecretScanningPushPlaceholders[oldFull]; v != nil {
		for _, ph := range v {
			ph.RepoKey = newFull
		}
		st.SecretScanningPushPlaceholders[newFull] = v
		delete(st.SecretScanningPushPlaceholders, oldFull)
		if st.Persist != nil {
			batch.Put("secret_scanning_push_placeholders", newFull, v)
			batch.Delete("secret_scanning_push_placeholders", oldFull)
		}
	}
	if v := st.SecretScanningPushBypasses[oldFull]; v != nil {
		for _, bypass := range v {
			bypass.RepoKey = newFull
		}
		st.SecretScanningPushBypasses[newFull] = v
		delete(st.SecretScanningPushBypasses, oldFull)
		if st.Persist != nil {
			batch.Put("secret_scanning_push_bypasses", newFull, v)
			batch.Delete("secret_scanning_push_bypasses", oldFull)
		}
	}

	if v := st.SecurityAdvisoriesByRepo[oldFull]; v != nil {
		st.SecurityAdvisoriesByRepo[newFull] = v
		for _, a := range v {
			if st.Persist != nil {
				batch.Put("security_advisories", strconv.Itoa(a.ID), a)
			}
		}
		delete(st.SecurityAdvisoriesByRepo, oldFull)
		if st.Persist != nil {
			batch.Delete("security_advisories", oldFull)
		}
	}
	for key, fix := range st.CodeScanningAutofixes {
		if fix.RepoKey == oldFull {
			newKey := autofixKey(newFull, fix.AlertNumber)
			fix.RepoKey = newFull
			st.CodeScanningAutofixes[newKey] = fix
			delete(st.CodeScanningAutofixes, key)
			if st.Persist != nil {
				batch.Put("code_scanning_autofixes", newKey, fix)
				batch.Delete("code_scanning_autofixes", key)
			}
		}
	}
	for _, up := range st.SARIFUploads {
		if up.RepoKey == oldFull {
			up.RepoKey = newFull
			if st.Persist != nil {
				batch.Put("sarif_uploads", up.ID, up)
			}
		}
	}
	if v := st.CodeQLDatabasesByRepo[oldFull]; v != nil {
		st.CodeQLDatabasesByRepo[newFull] = v
		for _, db := range v {
			db.RepoKey = newFull
			if st.Persist != nil {
				batch.Put("codeql_databases", strconv.Itoa(db.ID), db)
			}
		}
		delete(st.CodeQLDatabasesByRepo, oldFull)
	}
	for _, va := range st.CodeQLVariantAnalyses {
		changed := false
		if va.ControllerRepoKey == oldFull {
			va.ControllerRepoKey = newFull
			changed = true
		}
		for i := range va.ScannedRepositories {
			if va.ScannedRepositories[i].FullName == oldFull {
				va.ScannedRepositories[i].FullName = newFull
				changed = true
			}
		}
		for i, name := range va.NotFoundRepos {
			if name == oldFull {
				va.NotFoundRepos[i] = newFull
				changed = true
			}
		}
		if changed {
			batch.Put("codeql_variant_analyses", strconv.Itoa(va.ID), va)
		}
	}
	for _, rs := range st.Rulesets {
		if rs.RepoID == 0 || rs.Source != oldFull {
			continue
		}
		rs.Source = newFull
		if st.Persist != nil {
			batch.Put("repo_rulesets", strconv.Itoa(rs.ID), rs)
		}
	}
	renamedRepo := st.ReposByName[newFull]
	for _, suite := range st.RulesetSuites {
		if renamedRepo != nil && suite.RepositoryID == renamedRepo.ID {
			suite.RepositoryName = renamedRepo.Name
			if st.Persist != nil {
				batch.Put("ruleset_suites", strconv.Itoa(suite.ID), suite)
			}
		}
	}
	for _, project := range st.ProjectClassic {
		if project.RepoKey == oldFull {
			project.RepoKey = newFull
			if st.Persist != nil {
				batch.Put("projects_classic", strconv.Itoa(project.ID), project)
			}
		}
	}
	for _, cs := range st.Codespaces {
		if cs.RepoKey == oldFull {
			cs.RepoKey = newFull
			cs.UpdatedAt = st.CurrentTime()
			if st.Persist != nil {
				batch.Put("codespaces", strconv.Itoa(cs.ID), cs)
			}
		}
	}
	if pkgs := st.PackagesByOwnerKey[oldFull]; len(pkgs) > 0 {
		st.PackagesByOwnerKey[newFull] = pkgs
		delete(st.PackagesByOwnerKey, oldFull)
		for _, pkg := range pkgs {
			pkg.OwnerKey = newFull
			pkg.UpdatedAt = st.CurrentTime()
			if st.Persist != nil {
				batch.Put("packages", strconv.Itoa(pkg.ID), pkg)
			}
		}
	}

	for k, v := range st.EnvSecrets {
		repoKey, envName, found := strings.Cut(k, "\x1f")
		if found && repoKey == oldFull {
			newKey := newFull + "\x1f" + envName
			st.EnvSecrets[newKey] = v
			delete(st.EnvSecrets, k)
			if st.Persist != nil {
				batch.Put("env_secrets", newKey, v)
				batch.Delete("env_secrets", k)
			}
		}
	}
	for k, v := range st.EnvVariables {
		repoKey, envName, found := strings.Cut(k, "\x1f")
		if found && repoKey == oldFull {
			newKey := newFull + "\x1f" + envName
			st.EnvVariables[newKey] = v
			delete(st.EnvVariables, k)
			if st.Persist != nil {
				batch.Put("env_variables", newKey, v)
				batch.Delete("env_variables", k)
			}
		}
	}

	for _, wf := range st.Workflows {
		if wf.RepoFullName == oldFull {
			wf.RepoFullName = newFull
		}
	}
	// STORE-029: a workflow file's ID is StableWorkflowFileID(RepoFullName,
	// Path), so a rename must re-key it — rewriting only the field left the row
	// under the old hash and the next registration inserted a duplicate.
	// Snapshot first — never insert into a map being ranged.
	type workflowFileMove struct {
		oldID int64
		newID int64
		Wf    *WorkflowFile `json:"-"`
	}
	var wfMoves []workflowFileMove
	for oldID, wf := range st.WorkflowFiles {
		if wf.RepoFullName == oldFull {
			wfMoves = append(wfMoves, workflowFileMove{oldID: oldID, newID: StableWorkflowFileID(newFull, wf.Path), Wf: wf})
		}
	}
	for _, m := range wfMoves {
		m.Wf.RepoFullName = newFull
		m.Wf.ID = m.newID
		delete(st.WorkflowFiles, m.oldID)
		st.WorkflowFiles[m.newID] = m.Wf
		if st.Persist != nil {
			batch.Delete("workflow_files", strconv.FormatInt(m.oldID, 10))
			batch.Put("workflow_files", strconv.FormatInt(m.newID, 10), m.Wf)
		}
	}

	st.Misc.Mu.Lock()
	if v := st.Misc.PagesBuilds[oldFull]; v != nil {
		st.Misc.PagesBuilds[newFull] = v
		delete(st.Misc.PagesBuilds, oldFull)
		if st.Persist != nil {
			batch.Put("pages_builds", newFull, v)
			batch.Delete("pages_builds", oldFull)
		}
	}
	st.Misc.Mu.Unlock()

	// Users hold a repo's full name on their own record: the starred-repo map
	// (keyed by full name) and the ordered pinned-repo list both store it. The
	// repo's stargazer set moves with the repo struct, but these user-side copies
	// would otherwise keep naming the vacated address, so a starrer's starred
	// list and a pinner's profile would show a name that no longer resolves.
	for _, user := range st.Users {
		changed := false
		if starredAt, ok := user.StarredRepos[oldFull]; ok {
			user.StarredRepos[newFull] = starredAt
			delete(user.StarredRepos, oldFull)
			changed = true
		}
		for i, pinned := range user.PinnedRepos {
			if pinned == oldFull {
				user.PinnedRepos[i] = newFull
				changed = true
			}
		}
		if changed && st.Persist != nil {
			batch.Put("users", strconv.Itoa(user.ID), user)
		}
	}
}

// RenameBranch renames a git branch in a repository.
func (st *Store) RenameBranch(repoID int, branch, newName string) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	repo := st.Repos[repoID]
	if repo == nil {
		return false
	}
	owner, name, ok := SplitRepoFullName(repo.FullName)
	if !ok {
		return false
	}
	stor := st.GitStorages[owner+"/"+name]
	if stor == nil {
		return false
	}

	oldRef := plumbing.NewBranchReferenceName(branch)
	newRef := plumbing.NewBranchReferenceName(newName)
	ref, err := stor.Reference(oldRef)
	if err != nil {
		return false
	}
	if _, err := stor.Reference(newRef); err == nil {
		return false
	}
	if err := stor.SetReference(plumbing.NewHashReference(newRef, ref.Hash())); err != nil {
		return false
	}
	if err := stor.RemoveReference(oldRef); err != nil {
		return false
	}
	// One transaction: the branch-protection re-key and the repo's
	// default-branch/updated-at write commit together, so a crash can't duplicate
	// the protection under both names or disagree with the recorded default
	// branch (STORE-001/002).
	batch := NewPersistBatch(st.Persist)
	if repo.DefaultBranch == branch {
		repo.DefaultBranch = newName
		// Move HEAD too, or the next clone checks out nothing.
		if err := SetGitHeadBranch(stor, newName); err != nil {
			st.Logger.Error().Str("repo", repo.FullName).Err(err).Msg("rename branch: could not point git HEAD at the default branch")
		}
	}
	oldProtectionKey := BpKey(repo.ID, branch)
	newProtectionKey := BpKey(repo.ID, newName)
	st.Misc.Mu.Lock()
	if protection, ok := st.Misc.BranchProtection[oldProtectionKey]; ok {
		st.Misc.BranchProtection[newProtectionKey] = protection
		delete(st.Misc.BranchProtection, oldProtectionKey)
		batch.Put("branch_protection", newProtectionKey, protection)
		batch.Delete("branch_protection", oldProtectionKey)
	}
	if extras, ok := st.Misc.BranchProtectionExtras[oldProtectionKey]; ok {
		st.Misc.BranchProtectionExtras[newProtectionKey] = extras
		delete(st.Misc.BranchProtectionExtras, oldProtectionKey)
		batch.Put("branch_protection_extras", newProtectionKey, extras)
		batch.Delete("branch_protection_extras", oldProtectionKey)
	}
	st.Misc.Mu.Unlock()
	repo.UpdatedAt = st.CurrentTime()
	batch.Put("repos", strconv.Itoa(repo.ID), repo)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "repos", Err: err})
	}
	return true
}

// SetRepoFlag sets a boolean flag field on a repo by name.
func (st *Store) SetRepoFlag(repoID int, field string, value bool) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	repo := st.Repos[repoID]
	if repo == nil {
		return false
	}
	switch field {
	case "automated_security_fixes_enabled":
		repo.AutomatedSecurityFixesEnabled = value
	case "private_vulnerability_reporting_enabled":
		repo.PrivateVulnerabilityReportingEnabled = value
	case "vulnerability_alerts_enabled":
		repo.VulnerabilityAlertsEnabled = value
	default:
		return false
	}
	repo.UpdatedAt = st.CurrentTime()
	if st.Persist != nil {
		st.Persist.MustPut("repos", strconv.Itoa(repo.ID), repo)
	}
	return true
}

// SetRepoInteractionLimit sets the interaction limit for a repo.
func (st *Store) SetRepoInteractionLimit(repoID int, limit string, expiry *time.Time) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()

	repo := st.Repos[repoID]
	if repo == nil {
		return false
	}
	repo.InteractionLimit = limit
	repo.InteractionLimitExpiry = expiry
	repo.UpdatedAt = st.CurrentTime()
	if st.Persist != nil {
		st.Persist.MustPut("repos", strconv.Itoa(repo.ID), repo)
	}
	return true
}
