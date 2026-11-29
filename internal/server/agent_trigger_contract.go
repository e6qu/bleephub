package bleephub

// These field names and types mirror the pinned GitHub REST definition for
// creating repository automations. The same contract validates requests and
// powers the repository's trigger discovery response.
type agentTriggerField struct {
	Kind     string
	Required bool
	Allowed  []string
}

var agentTriggerContract = map[string]map[string]agentTriggerField{
	"automation_completed": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"automation_ids":         {Kind: "array", Required: true},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"automation_failed": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"automation_ids":         {Kind: "array", Required: true},
		"reasons":                {Kind: "array", Required: false, Allowed: []string{"reported", "crashed", "timed_out"}},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"code_scanning_alert": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"dependabot_alert": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"discussion_comment": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"body_substring":         {Kind: "string", Required: false},
		"categories":             {Kind: "array", Required: false},
		"comment_types":          {Kind: "array", Required: false, Allowed: []string{"comment", "reply"}},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"discussion_opened": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"body_substring":         {Kind: "string", Required: false},
		"categories":             {Kind: "array", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"discussion_updated": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"body_substring":         {Kind: "string", Required: false},
		"categories":             {Kind: "array", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"interval": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"cadence":                {Kind: "array", Required: true, Allowed: []string{"hourly", "daily", "weekly"}},
		"day_of_week":            {Kind: "integer", Required: false},
		"hour_utc":               {Kind: "integer", Required: false},
		"minute_utc":             {Kind: "integer", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"issue_assigned": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"assignees":              {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"issue_closed": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"issue_comment": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"body_substring":         {Kind: "string", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"issue_labeled": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"labels":                 {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"issue_opened": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"issue_reopened": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_assigned": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"assignees":              {Kind: "array", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_closed": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_comment": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"body_substring":         {Kind: "string", Required: false},
		"comment_types":          {Kind: "array", Required: true, Allowed: []string{"timeline_comment", "review_comment"}},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_converted_to_draft": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_labeled": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"labels":                 {Kind: "array", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_merge_conflict": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_merged": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_opened": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_ready_for_review": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_reopened": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_review_dismissed": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_review_requested": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_review_submitted": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"states":                 {Kind: "array", Required: true, Allowed: []string{"approved", "changes_requested", "commented"}},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_review_thread_resolved": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_review_thread_unresolved": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"pull_request_synchronize": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"paths":                  {Kind: "array", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"secret_scanning_alert": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"sub_issue_added": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"query":                  {Kind: "string", Required: false},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
	"workflow_run": {
		"allow_copilot_triggers": {Kind: "boolean", Required: false},
		"conclusions":            {Kind: "array", Required: true, Allowed: []string{"failure"}},
		"query":                  {Kind: "string", Required: false},
		"workflows":              {Kind: "array", Required: true},
		"write_scope":            {Kind: "string", Required: false, Allowed: []string{"trigger", "repository"}},
	},
}
