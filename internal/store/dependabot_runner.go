package store

// DependabotRunnerSettings holds a repository's choice for dependency updates.
// An absent label selects GitHub's standard hosted runners.
type DependabotRunnerSettings struct {
	Label string `json:"label,omitempty"`
	Group string `json:"group,omitempty"`
}

func (st *Store) CanUseLabeledDependabotRunner(repo *Repo) bool {
	if repo == nil || (!repo.Private && repo.Visibility != "internal") {
		return false
	}
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	if permissions := st.RepoActionsPermissions[repo.FullName]; permissions != nil && !permissions.Enabled {
		return false
	}
	if repo.OwnerType == "Organization" {
		org := st.Orgs[repo.OwnerID]
		if org == nil {
			return false
		}
		if permissions := st.LookupOrgActionsPermissionsLocked(org.Login); permissions != nil {
			switch permissions.EnabledRepositories {
			case "none":
				return false
			case "selected":
				for _, id := range permissions.SelectedRepositoryIDs {
					if id == repo.ID {
						return true
					}
				}
				return false
			}
		}
	}
	return true
}
