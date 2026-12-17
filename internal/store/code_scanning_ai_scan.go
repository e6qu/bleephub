package store

import (
	"errors"
	"io/fs"
)

// AI Scan on pull requests is a setting with two levels. An organization turns
// it on or off for itself; its repositories inherit that. A repository of an
// enabled organization may opt out, but one of a disabled organization cannot
// opt in — the narrower scope may restrict the broader one and never widen it,
// the rule the Actions enablement chain follows too.

const (
	CodeScanningAIScanEnabled  = "enabled"
	CodeScanningAIScanDisabled = "disabled"
)

var (
	ErrOrgDisallowsPRAIScan                  = errors.New("AI Scan is disabled by the organization and cannot be enabled for this repository")
	ErrScheduledAIScanRequiresRepositoryScan = errors.New("scheduled scans require repository_scan to be enabled")
)

type RepoAIScanSettings struct {
	PullRequest string `json:"pr_scan"`
	Repository  string `json:"repository_scan"`
	Scheduled   string `json:"scheduled_repository_scan"`
}

// OrgCodeScanningAIScan reports the organization's setting.
func (st *Store) OrgCodeScanningAIScan(orgLogin string) string {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	return st.orgCodeScanningAIScanLocked(st.OrgByLoginLocked(orgLogin))
}

func (st *Store) orgCodeScanningAIScanLocked(org *Org) string {
	if org != nil && org.CodeScanningAIScan == CodeScanningAIScanEnabled {
		return CodeScanningAIScanEnabled
	}
	return CodeScanningAIScanDisabled
}

// RepoCodeScanningAIScan reports the settings currently in effect.
func (st *Store) RepoCodeScanningAIScan(repoID int) (RepoAIScanSettings, bool) {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	current := st.Repos[repoID]
	if current == nil {
		return RepoAIScanSettings{}, false
	}
	return st.repoAIScanSettingsLocked(current), true
}

func (st *Store) repoAIScanSettingsLocked(repo *Repo) RepoAIScanSettings {
	settings := RepoAIScanSettings{CodeScanningAIScanDisabled, CodeScanningAIScanDisabled, CodeScanningAIScanDisabled}
	if repo.OwnerType == "Organization" {
		if st.orgCodeScanningAIScanLocked(st.Orgs[repo.OwnerID]) == CodeScanningAIScanEnabled && repo.CodeScanningAIScan != CodeScanningAIScanDisabled {
			settings.PullRequest = CodeScanningAIScanEnabled
		}
	} else if repo.CodeScanningAIScan == CodeScanningAIScanEnabled {
		settings.PullRequest = CodeScanningAIScanEnabled
	}
	if repo.CodeScanningRepositoryAIScan == CodeScanningAIScanEnabled {
		settings.Repository = CodeScanningAIScanEnabled
		if repo.CodeScanningScheduledAIScan == CodeScanningAIScanEnabled {
			settings.Scheduled = CodeScanningAIScanEnabled
		}
	}
	return settings
}

// UpdateRepoCodeScanningAIScan applies the nonempty settings in one transaction.
func (st *Store) UpdateRepoCodeScanningAIScan(repoID int, patch RepoAIScanSettings) (RepoAIScanSettings, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	current := st.Repos[repoID]
	if current == nil {
		return RepoAIScanSettings{}, fs.ErrNotExist
	}
	if patch.PullRequest == CodeScanningAIScanEnabled && current.OwnerType == "Organization" &&
		st.orgCodeScanningAIScanLocked(st.Orgs[current.OwnerID]) == CodeScanningAIScanDisabled {
		return RepoAIScanSettings{}, ErrOrgDisallowsPRAIScan
	}
	repository := current.CodeScanningRepositoryAIScan
	if patch.Repository != "" {
		repository = patch.Repository
	}
	if patch.Scheduled == CodeScanningAIScanEnabled && repository != CodeScanningAIScanEnabled {
		return RepoAIScanSettings{}, ErrScheduledAIScanRequiresRepositoryScan
	}
	st.updateRepoLocked(current, func(repo *Repo) {
		if patch.PullRequest != "" {
			repo.CodeScanningAIScan = patch.PullRequest
		}
		repo.CodeScanningRepositoryAIScan = repository
		if repository != CodeScanningAIScanEnabled {
			repo.CodeScanningScheduledAIScan = CodeScanningAIScanDisabled
		} else if patch.Scheduled != "" {
			repo.CodeScanningScheduledAIScan = patch.Scheduled
		}
	})
	return st.repoAIScanSettingsLocked(st.Repos[repoID]), nil
}
