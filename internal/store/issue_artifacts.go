package store

import (
	"slices"
	"strconv"
	"time"
)

type IssueArtifactVersion struct {
	Number    int
	Name      string
	Body      string
	CommitOID string `json:"commit_oid,omitempty"`
	ActorID   int
	CreatedAt time.Time
}

type IssueArtifact struct {
	ID        int64
	Number    int
	Type      string
	CreatorID int
	Versions  []IssueArtifactVersion
}

func cloneIssueArtifacts(artifacts []IssueArtifact) []IssueArtifact {
	out := slices.Clone(artifacts)
	for i := range out {
		out[i].Versions = slices.Clone(out[i].Versions)
	}
	return out
}

func (st *Store) CreateIssueArtifact(issueID, actor int, kind, name, body string) *IssueArtifact {
	var created IssueArtifact
	if !st.UpdateIssue(issueID, func(issue *Issue) {
		number := issue.NextArtifactNumber + 1
		issue.NextArtifactNumber = number
		created = IssueArtifact{
			ID: int64(issueID)<<32 | int64(number), Number: number, Type: kind, CreatorID: actor,
			Versions: []IssueArtifactVersion{{Number: 1, Name: name, Body: body, ActorID: actor, CreatedAt: st.CurrentTime()}},
		}
		issue.Artifacts = append(issue.Artifacts, created)
	}) {
		return nil
	}
	return &created
}

func (st *Store) ChangeIssueArtifact(issueID, number int, change func(*IssueArtifact) bool) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	issue := st.Issues[issueID]
	if issue == nil {
		return false
	}
	for index := range issue.Artifacts {
		artifact := &issue.Artifacts[index]
		if artifact.Number != number {
			continue
		}
		if change(artifact) {
			issue.Artifacts = slices.Delete(issue.Artifacts, index, index+1)
		}
		issue.UpdatedAt = st.CurrentTime()
		if st.Persist != nil {
			st.Persist.MustPut("issues", strconv.Itoa(issue.ID), issue)
		}
		return true
	}
	return false
}
