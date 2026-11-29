package store

import "github.com/google/uuid"

type CopilotCodeReviewRunner struct {
	Type                         string
	Labels                       []string
	Group                        string
	AllowRepositoryCustomization bool
}

type CopilotOrgReviewSettings struct {
	Policy string
	Effort string
	Runner CopilotCodeReviewRunner
}

type CopilotRepoReviewSettings struct {
	Effort                  string
	SeverityFilter          string
	CustomInstructions      *bool
	MCPEnabled              bool
	CrossRepoContextEnabled bool
}

func (st *Store) EnterpriseCopilotCodeReviewPolicy() string {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	return st.EnterpriseSettings.CopilotCodeReviewPolicy
}

func (st *Store) SetEnterpriseCopilotCodeReviewPolicy(policy string) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	st.EnterpriseSettings.CopilotCodeReviewPolicy = policy
	st.PersistEnterpriseSettings()
}

// CopilotReviewRequest records a review request while it is pending delivery.
type CopilotReviewRequest struct {
	NodeID      string
	RequesterID int
	Effort      string
	State       string
}

func (st *Store) QueueCopilotCodeReview(prID, requesterID int, effort string) (CopilotReviewRequest, bool) {
	var request CopilotReviewRequest
	var alreadyPending bool
	if !st.UpdatePullRequest(prID, func(pr *PullRequest) {
		if pr.CopilotReview.State == "PENDING" {
			alreadyPending = true
			return
		}
		request = CopilotReviewRequest{
			NodeID: "CRR_" + uuid.NewString(), RequesterID: requesterID, Effort: effort, State: "PENDING",
		}
		pr.CopilotReview = request
	}) {
		return CopilotReviewRequest{}, false
	}
	return request, alreadyPending
}
