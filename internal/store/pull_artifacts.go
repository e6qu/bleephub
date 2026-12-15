package store

import (
	"errors"
	"slices"
	"strconv"
)

var (
	ErrPullArtifactMissing  = errors.New("artifact not found")
	ErrPullArtifactConflict = errors.New("artifact already exists with a different type or matches more than once")
)

type PullArtifactChange struct {
	Number    int
	Name      string
	ActorID   int
	Kind      string
	Body      *string
	CommitOID *string
	Upsert    bool
	Delete    bool
}

// ChangePullArtifact resolves the artifact and appends its new version under the
// same lock. Concurrent upserts by an actor for a name share one artifact number.
func (st *Store) ChangePullArtifact(prID int, change PullArtifactChange) (IssueArtifact, bool, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	pr := st.PullRequests[prID]
	if pr == nil || pr.Archived || st.Repos[pr.RepoID] == nil || st.Repos[pr.RepoID].Archived {
		return IssueArtifact{}, false, ErrPullArtifactMissing
	}
	index := -1
	for i, a := range pr.Artifacts {
		if change.Number != 0 && a.Number == change.Number ||
			change.Number == 0 && a.CreatorID == change.ActorID && a.Versions[0].Name == change.Name {
			if index >= 0 {
				return IssueArtifact{}, false, ErrPullArtifactConflict
			}
			index = i
		}
	}
	created := index < 0 && change.Upsert
	if index < 0 && !created {
		return IssueArtifact{}, false, ErrPullArtifactMissing
	}
	if !created && change.Upsert && pr.Artifacts[index].Type != change.Kind {
		return IssueArtifact{}, false, ErrPullArtifactConflict
	}
	next := *pr
	next.Artifacts = slices.Clone(pr.Artifacts)
	var artifact IssueArtifact
	switch {
	case change.Delete:
		next.Artifacts = slices.Delete(next.Artifacts, index, index+1)
	case created:
		next.NextArtifactNumber++
		artifact = IssueArtifact{
			ID: int64(prID)<<32 | int64(next.NextArtifactNumber), Number: next.NextArtifactNumber,
			Type: change.Kind, CreatorID: change.ActorID,
		}
	default:
		artifact = next.Artifacts[index]
		artifact.Versions = slices.Clone(artifact.Versions)
	}
	if !change.Delete {
		version := IssueArtifactVersion{Name: change.Name}
		if !created {
			version = artifact.Versions[len(artifact.Versions)-1]
		}
		version.Number++
		version.ActorID = change.ActorID
		version.CreatedAt = st.CurrentTime()
		if change.Body != nil {
			version.Body = *change.Body
		}
		if change.Upsert {
			version.CommitOID = ""
		}
		if change.CommitOID != nil {
			version.CommitOID = *change.CommitOID
		}
		artifact.Versions = append(artifact.Versions, version)
		if created {
			next.Artifacts = append(next.Artifacts, artifact)
		} else {
			next.Artifacts[index] = artifact
		}
	}
	if st.Persist != nil {
		st.Persist.MustPut("pull_requests", strconv.Itoa(prID), &next)
	}
	*pr = next
	artifact.Versions = slices.Clone(artifact.Versions)
	return artifact, created, nil
}
