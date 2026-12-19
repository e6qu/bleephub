package graphqlapi

import (
	"strconv"
	"strings"

	"github.com/e6qu/bleephub/internal/store"
	"github.com/graphql-go/graphql"
)

func planningStatusNodeID(status store.PlanningStatus) string {
	return "PS_" + strconv.Itoa(status.ID)
}

func planningStatusByNodeID(id string) (store.PlanningStatus, bool) {
	for _, status := range store.PlanningStatuses {
		if id == planningStatusNodeID(status) {
			return status, true
		}
	}
	return store.PlanningStatus{}, false
}

func planningStatusToGQL(status store.PlanningStatus) map[string]interface{} {
	state, reason := status.IssueState()
	var stateReason interface{}
	if reason != "" {
		stateReason = strings.ToUpper(reason)
	}
	categoryNames := map[string]string{
		"backlog": "Backlog", "planned": "Planned", "started": "Started",
		"completed": "Completed", "not_planned": "Not planned", "duplicate": "Duplicate",
	}
	return map[string]interface{}{
		"__typename": "PlanningStatus",
		"id":         planningStatusNodeID(status),
		"name":       status.Name,
		"category": map[string]interface{}{
			"key": status.Category, "name": categoryNames[status.Category],
			"state": strings.ToUpper(state), "stateReason": stateReason,
		},
	}
}

// A native state update can supersede an assigned status independently of
// the planning API. Only report an assignment compatible with the PR state.
func pullRequestPlanningStatus(pr *store.PullRequest) interface{} {
	if pr.PlanningStatusID == 0 {
		return nil
	}
	for _, status := range store.PlanningStatuses {
		if pr.PlanningStatusID != status.ID {
			continue
		}
		state, _ := status.IssueState()
		if (pr.State == "MERGED" && status.Category == "completed") ||
			(pr.State != "MERGED" && strings.EqualFold(pr.State, state)) {
			return planningStatusToGQL(status)
		}
	}
	return nil
}

func (s *Resolver) addPlanningStatusFields(user, org, repo, pullRequest, mutation *graphql.Object, node *graphql.Interface, nodeTypes map[string]*graphql.Object) {
	category := graphql.NewObject(graphql.ObjectConfig{
		Name: "PlanningStatusCategory",
		Fields: graphql.Fields{
			"key": gqlNonNull(graphql.String), "name": gqlNonNull(graphql.String),
			"state":       gqlNonNull(s.sharedEnum("IssueState", "OPEN", "CLOSED")),
			"stateReason": gqlField(s.graphQLEnum("IssueStateReason", "COMPLETED", "DUPLICATE", "NOT_PLANNED", "REOPENED")),
		},
	})
	statusType := graphql.NewObject(graphql.ObjectConfig{
		Name:       "PlanningStatus",
		Interfaces: []*graphql.Interface{node},
		Fields: graphql.Fields{
			"id": gqlNonNull(graphql.ID), "name": gqlNonNull(graphql.String), "category": gqlNonNull(category),
		},
	})
	nodeTypes["PlanningStatus"] = statusType
	edge := graphql.NewObject(graphql.ObjectConfig{
		Name:   "PlanningStatusEdge",
		Fields: graphql.Fields{"cursor": gqlNonNull(graphql.String), "node": gqlField(statusType)},
	})
	connection := graphql.NewObject(graphql.ObjectConfig{
		Name: "PlanningStatusConnection",
		Fields: graphql.Fields{
			"nodes": gqlField(graphql.NewList(statusType)), "edges": gqlField(graphql.NewList(edge)),
			"pageInfo": gqlNonNull(s.gqlPageInfoType()), "totalCount": gqlNonNull(graphql.Int),
		},
	})
	for _, owner := range []*graphql.Object{user, org, repo} {
		owner.AddFieldConfig("planningStatuses", &graphql.Field{
			Type: connection, Args: relayConnectionArgs(),
			Resolve: func(p graphql.ResolveParams) (interface{}, error) {
				nodes := make([]map[string]interface{}, 0, len(store.PlanningStatuses))
				for _, status := range store.PlanningStatuses {
					nodes = append(nodes, planningStatusToGQL(status))
				}
				return paginateGQLMaps(nodes, p.Args), nil
			},
		})
	}
	pullRequest.AddFieldConfig("planningStatus", gqlField(statusType))
	pullRequest.AddFieldConfig("viewerCanSetPlanningStatus", s.prBoolField(func(viewer *store.User, authorID int, read, write, _ bool) bool {
		return viewer != nil && read && (write || viewer.ID == authorID)
	}))
	input := s.mutationInput("SetPullRequestStatusInput", graphql.InputObjectConfigFieldMap{
		"pullRequestId": gqlNonNullInputOf(graphql.ID), "statusId": gqlNonNullInputOf(graphql.ID),
		"clientMutationId": &graphql.InputObjectFieldConfig{Type: graphql.String},
	})
	payload := s.mutationObject("SetPullRequestStatusPayload", graphql.Fields{
		"pullRequest": gqlField(pullRequest), "clientMutationId": gqlField(graphql.String),
	})
	s.registerMutation(mutation, "setPullRequestStatus", &graphql.Field{
		Type: payload, Args: graphql.FieldConfigArgument{"input": &graphql.ArgumentConfig{Type: graphql.NewNonNull(input)}},
		Resolve: s.resolveSetPullRequestStatus,
	})
}

func (s *Resolver) resolveSetPullRequestStatus(p graphql.ResolveParams) (interface{}, error) {
	input, _ := p.Args["input"].(map[string]interface{})
	statusID, _ := input["statusId"].(string)
	status, ok := planningStatusByNodeID(statusID)
	if !ok {
		return nil, gqlMissingNode("PlanningStatus", statusID)
	}
	prID, _ := input["pullRequestId"].(string)
	pr := store.FindPullRequestByNodeID(s.store, prID)
	if pr == nil {
		return nil, gqlMissingNode("PullRequest", prID)
	}
	user := s.ghUserFromContext(p.Context)
	updated, action, err := s.store.SetPullRequestPlanningStatus(pr.ID, user.ID, status)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, gqlMissingNode("PullRequest", prID)
	}
	s.emitPullRequestAction(updated, user, action, action != "")
	return map[string]interface{}{"pullRequest": pullRequestToGQL(updated, s.store), "clientMutationId": input["clientMutationId"]}, nil
}
