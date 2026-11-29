package bleephub

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/e6qu/bleephub/internal/store"
)

func validateAutomationConfig(w http.ResponseWriter, config store.AgentAutomationConfig) bool {
	if strings.TrimSpace(config.Name) == "" || strings.TrimSpace(config.Prompt) == "" ||
		(config.Type != "personal" && config.Type != "shared") {
		store.WriteGHValidationError(w, "AgentAutomation", "configuration", "invalid")
		return false
	}
	for event, raw := range config.Triggers {
		fields, supported := agentTriggerContract[event]
		var actual map[string]json.RawMessage
		if !supported || json.Unmarshal(raw, &actual) != nil || actual == nil {
			store.WriteGHValidationError(w, "AgentAutomation", "triggers."+event, "invalid")
			return false
		}
		for key, field := range fields {
			if _, present := actual[key]; field.Required && !present {
				store.WriteGHValidationError(w, "AgentAutomation", "triggers."+event+"."+key, "missing_field")
				return false
			}
		}
		for key, value := range actual {
			field, present := fields[key]
			if !present || !validAgentTriggerField(key, field, value) {
				store.WriteGHValidationError(w, "AgentAutomation", "triggers."+event+"."+key, "invalid")
				return false
			}
		}
	}
	return true
}

func validAgentTriggerField(key string, field agentTriggerField, raw json.RawMessage) bool {
	if bytes.Equal(raw, []byte("null")) {
		return false
	}
	switch field.Kind {
	case "string":
		var value string
		return json.Unmarshal(raw, &value) == nil &&
			(key != "query" || strings.TrimSpace(value) != "") &&
			(len(field.Allowed) == 0 || slices.Contains(field.Allowed, value))
	case "boolean":
		var value bool
		return json.Unmarshal(raw, &value) == nil
	case "integer":
		var value int
		if json.Unmarshal(raw, &value) != nil {
			return false
		}
		switch key {
		case "day_of_week":
			return value >= 0 && value <= 6
		case "hour_utc":
			return value >= 0 && value <= 23
		case "minute_utc":
			return value >= 0 && value <= 45 && value%15 == 0
		}
		return true
	case "array":
		var values []string
		if json.Unmarshal(raw, &values) != nil || (field.Required && len(values) == 0) {
			return false
		}
		seen := map[string]bool{}
		for _, value := range values {
			if strings.TrimSpace(value) == "" || seen[value] ||
				(len(field.Allowed) != 0 && !slices.Contains(field.Allowed, value)) {
				return false
			}
			seen[value] = true
		}
		return true
	}
	return false
}

func (s *Server) handleAutomationTriggers(w http.ResponseWriter, r *http.Request) {
	if repo, _, _ := s.automationResource(w, r, false); repo == nil {
		return
	}
	out := make([]map[string]interface{}, 0, len(agentTriggerContract))
	for _, event := range slices.Sorted(maps.Keys(agentTriggerContract)) {
		fields := agentTriggerContract[event]
		properties := make([]map[string]interface{}, 0, len(fields))
		for _, label := range slices.Sorted(maps.Keys(fields)) {
			field := fields[label]
			schema := map[string]interface{}{"type": field.Kind}
			if field.Kind == "array" {
				item := map[string]interface{}{"type": "string"}
				if len(field.Allowed) > 0 {
					item["enum"] = field.Allowed
				}
				schema["items"] = item
			} else if len(field.Allowed) > 0 {
				schema["enum"] = field.Allowed
			}
			properties = append(properties, map[string]interface{}{
				"id": label, "label": strings.ReplaceAll(label, "_", " "),
				"required": field.Required, "schema": schema,
			})
		}
		title := strings.ReplaceAll(event, "_", " ")
		out = append(out, map[string]interface{}{
			"id": event, "title": title, "description": "Runs on " + title, "fields": properties,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAutomationTools(w http.ResponseWriter, r *http.Request) {
	repo, _, _ := s.automationResource(w, r, false)
	if repo == nil {
		return
	}
	groups := make([]map[string]interface{}, 0, 2)
	if s.viewerHasRepoPermission(r.Context(), repo, store.ScopeContents, store.PermRead) {
		groups = append(groups, map[string]interface{}{
			"id": "repository", "title": "Repository", "tools": []map[string]string{
				{"id": "github/get_file_contents", "title": "Read file", "description": "Read a file in the repository.", "scope": "read"},
			},
		})
	}
	if repo.HasIssues && s.viewerHasRepoPermission(r.Context(), repo, store.ScopeIssues, store.PermRead) {
		groups = append(groups, map[string]interface{}{
			"id": "issues", "title": "Issues", "tools": []map[string]string{
				{"id": "github/issue_read", "title": "Read issue", "description": "Read an issue in the repository.", "scope": "read"},
			},
		})
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"tool_groups": groups, "mcp_servers": []interface{}{}})
}
