package store

import (
	"errors"
	"slices"
	"strconv"
	"strings"
)

var (
	ErrAgentMergePullNotFound = errors.New("pull request not found")
	ErrAgentMergeUnavailable  = errors.New("this pull request is ineligible for Agent Merge")
	ErrAgentMergeNotLicensed  = errors.New("enrollment requires a Copilot seat and an eligible repository")
	ErrAgentMergeWrongUser    = errors.New("only the user who enabled Agent Merge can change its allowed actions")
)

func (st *Store) SetAgentMergeEnrollment(prID, viewerID int, allowedActions []string) (AgentMergeEnrollment, bool, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	pr := st.PullRequests[prID]
	if pr == nil {
		return AgentMergeEnrollment{}, false, ErrAgentMergePullNotFound
	}
	next := pr.AgentMerge
	if len(allowedActions) == 0 {
		if next.UserID != 0 {
			st.saveAgentMergeEnrollmentLocked(pr, AgentMergeEnrollment{})
		}
		return AgentMergeEnrollment{}, false, nil
	}
	repo := st.Repos[pr.RepoID]
	if repo == nil || repo.Archived || pr.Archived || !strings.EqualFold(pr.State, "open") || PullRequestHeadRepoID(pr) != repo.ID {
		return AgentMergeEnrollment{}, false, ErrAgentMergeUnavailable
	}
	if repo.OwnerType == "Organization" {
		org := st.Orgs[repo.OwnerID]
		if org == nil {
			return AgentMergeEnrollment{}, false, ErrAgentMergeNotLicensed
		}
		seat := st.CopilotSeats[org.Login][viewerID]
		policy := st.copilotCodingAgentPermsReadLocked(org.Login)
		if seat == nil || copilotSeatExpired(seat, st.CurrentTime()) || policy.EnabledRepositories == "none" ||
			policy.EnabledRepositories == "selected" && !slices.Contains(policy.SelectedRepositoryIDs, repo.ID) {
			return AgentMergeEnrollment{}, false, ErrAgentMergeNotLicensed
		}
	}
	for _, stack := range st.PullRequestStacks[repo.FullName] {
		if slices.Contains(stack.PullRequests, pr.Number) {
			return AgentMergeEnrollment{}, false, ErrAgentMergeUnavailable
		}
	}
	created := next.UserID == 0
	if !created && next.UserID != viewerID {
		return AgentMergeEnrollment{}, false, ErrAgentMergeWrongUser
	}
	now := st.CurrentTime()
	if created {
		next.CreatedAt = now
		next.UserID = viewerID
	}
	next.UpdatedAt = now
	next.Actions = slices.Clone(allowedActions)
	st.saveAgentMergeEnrollmentLocked(pr, next)
	next.Actions = slices.Clone(next.Actions)
	return next, created, nil
}

func (st *Store) saveAgentMergeEnrollmentLocked(pr *PullRequest, enrollment AgentMergeEnrollment) {
	next := *pr
	next.AgentMerge = enrollment
	if st.Persist != nil {
		st.Persist.MustPut("pull_requests", strconv.Itoa(pr.ID), &next)
	}
	pr.AgentMerge = enrollment
}
