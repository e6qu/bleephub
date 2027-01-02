package store

import (
	"errors"
	"strconv"
)

var errMergedPullRequestPlanningStatus = errors.New("merged pull requests only accept the Done planning status")

// GitHub defines stable status IDs and a fixed display order shared by all
// repositories that accept issues.
type PlanningStatus struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
}

var PlanningStatuses = [...]PlanningStatus{
	{ID: 2, Name: "Backlog", Category: "backlog"},
	{ID: 3, Name: "Todo", Category: "planned"},
	{ID: 4, Name: "In progress", Category: "started"},
	{ID: 8, Name: "In review", Category: "started"},
	{ID: 5, Name: "Done", Category: "completed"},
	{ID: 6, Name: "Not planned", Category: "not_planned"},
	{ID: 7, Name: "Duplicate", Category: "duplicate"},
}

func (status PlanningStatus) IssueState() (state, reason string) {
	switch status.Category {
	case "completed":
		return "closed", "completed"
	case "not_planned":
		return "closed", "not_planned"
	case "duplicate":
		return "closed", "duplicate"
	default:
		return "open", ""
	}
}

// SetPullRequestPlanningStatus applies a status and records any state change
// in the same store transaction. The caller verifies permission to close or
// reopen the pull request.
func (st *Store) SetPullRequestPlanningStatus(id, actorID int, status PlanningStatus) (*PullRequest, string, error) {
	state, _ := status.IssueState()
	var closedHead *string
	if state == "closed" {
		var err error
		closedHead, err = st.PreparePullRequestClose(id)
		if err != nil {
			return nil, "", errors.New("pull request head lookup failed")
		}
	}

	st.Mu.Lock()
	defer st.Mu.Unlock()
	pr := st.PullRequests[id]
	if pr == nil {
		return nil, "", nil
	}
	var action string
	now := st.CurrentTime()
	switch pr.State {
	case "MERGED":
		if status.Category != "completed" {
			return nil, "", errMergedPullRequestPlanningStatus
		}
	case "OPEN":
		if state == "closed" {
			if closedHead == nil {
				return nil, "", errors.New("pull request state changed while setting planning status")
			}
			pr.State, pr.ClosedAt, pr.AutoMerge = "CLOSED", &now, nil
			pr.HeadSHA = closedHead
			action = "closed"
		}
	case "CLOSED":
		if state == "open" {
			pr.State, pr.ClosedAt = "OPEN", nil
			pr.HeadSHA = nil
			action = "reopened"
		}
	}
	if action == "" && pr.PlanningStatusID == status.ID {
		return clonePullRequest(pr), "", nil
	}
	pr.PlanningStatusID = status.ID
	pr.UpdatedAt = now
	batch := NewPersistBatch(st.Persist)
	if action != "" {
		st.recordPullRequestEventBatchLocked(batch, pr.RepoID, pr.ID, actorID, action, "", 0)
	}
	batch.Put("pull_requests", strconv.Itoa(pr.ID), pr)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "pull_requests", Err: err})
	}
	return clonePullRequest(pr), action, nil
}
