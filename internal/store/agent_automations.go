package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/google/uuid"
)

type AgentAutomationConfig struct {
	Name              string                     `json:"name"`
	Prompt            string                     `json:"prompt"`
	Type              string                     `json:"type"`
	Enabled           bool                       `json:"enabled"`
	RequireActorWrite bool                       `json:"require_actor_write_permission"`
	ContinuousHistory bool                       `json:"continuous_history"`
	Model             string                     `json:"model,omitempty"`
	ReasoningEffort   string                     `json:"reasoning_effort,omitempty"`
	Tools             []string                   `json:"tools,omitempty"`
	Triggers          map[string]json.RawMessage `json:"triggers,omitempty"`
}

type AgentAutomation struct {
	AgentAutomationConfig
	ID                   string
	RepoID               int
	CreatorID            int
	CreatedAt            time.Time
	UpdatedAt            time.Time
	Revisions            []AgentAutomationRevision
	TagID                string
	TagMembershipVersion string
}

type AgentAutomationRevision struct {
	ID         string
	Number     int
	ChangeType string
	EditorID   int
	ChangedAt  time.Time
	Snapshot   AgentAutomationConfig
}

func cloneAutomationConfig(config AgentAutomationConfig) AgentAutomationConfig {
	config.Tools = slices.Clone(config.Tools)
	config.Triggers = maps.Clone(config.Triggers)
	for key, raw := range config.Triggers {
		config.Triggers[key] = slices.Clone(raw)
	}
	return config
}

func cloneAgentAutomation(a *AgentAutomation) *AgentAutomation {
	out := *a
	out.AgentAutomationConfig = cloneAutomationConfig(out.AgentAutomationConfig)
	out.Revisions = slices.Clone(out.Revisions)
	for i := range out.Revisions {
		out.Revisions[i].Snapshot = cloneAutomationConfig(out.Revisions[i].Snapshot)
	}
	return &out
}

func (a *AgentAutomation) appendRevision(change string, editorID int) {
	number := len(a.Revisions) + 1
	a.Revisions = append(a.Revisions, AgentAutomationRevision{
		ID: fmt.Sprintf("%s:%012d", a.ID, number), Number: number, ChangeType: change,
		EditorID: editorID, ChangedAt: a.UpdatedAt, Snapshot: cloneAutomationConfig(a.AgentAutomationConfig),
	})
}

func (st *Store) CreateAgentAutomation(repoID, creator int, config AgentAutomationConfig) *AgentAutomation {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	if st.Repos[repoID] == nil {
		return nil
	}
	now := st.CurrentTime()
	a := &AgentAutomation{
		ID: uuid.NewString(), RepoID: repoID, CreatorID: creator,
		CreatedAt: now, UpdatedAt: now, AgentAutomationConfig: cloneAutomationConfig(config),
	}
	a.appendRevision("created", creator)
	if st.Persist != nil {
		st.Persist.MustPut("agent_automations", a.ID, a)
	}
	st.AgentAutomations[a.ID] = a
	return cloneAgentAutomation(a)
}

func (st *Store) AgentAutomation(repoID int, id string) *AgentAutomation {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	a := st.AgentAutomations[id]
	if a == nil || a.RepoID != repoID {
		return nil
	}
	return cloneAgentAutomation(a)
}

func (st *Store) ListAgentAutomations(repoID int) []*AgentAutomation {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	out := make([]*AgentAutomation, 0)
	for _, a := range st.AgentAutomations {
		if repoID == 0 || a.RepoID == repoID {
			out = append(out, cloneAgentAutomation(a))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

func (st *Store) UpdateAgentAutomation(repoID, editor int, id string, update func(*AgentAutomationConfig) bool) (*AgentAutomation, bool) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	current := st.AgentAutomations[id]
	if current == nil || current.RepoID != repoID {
		return nil, false
	}
	a := cloneAgentAutomation(current)
	if !update(&a.AgentAutomationConfig) {
		return nil, true
	}
	change := "edited"
	if current.Enabled != a.Enabled {
		change = "disabled"
		if a.Enabled {
			change = "enabled"
		}
	}
	a.UpdatedAt = st.CurrentTime()
	a.appendRevision(change, editor)
	if st.Persist != nil {
		st.Persist.MustPut("agent_automations", id, a)
	}
	st.AgentAutomations[id] = a
	return cloneAgentAutomation(a), true
}

func (st *Store) DeleteAgentAutomation(repoID int, id string) bool {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	a := st.AgentAutomations[id]
	if a == nil || a.RepoID != repoID {
		return false
	}
	if st.Persist != nil {
		st.Persist.MustDelete("agent_automations", id)
	}
	delete(st.AgentAutomations, id)
	return true
}

func (st *Store) QueueAgentAutomation(repoID int, id, context string) (*AgentTask, bool) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	a := st.AgentAutomations[id]
	repo := st.Repos[repoID]
	if a == nil || repo == nil || a.RepoID != repoID {
		return nil, false
	}
	if !a.Enabled {
		return nil, true
	}
	creator := st.Users[a.CreatorID]
	if creator == nil {
		return nil, false
	}
	prompt := a.Prompt
	if context != "" {
		prompt += "\n\n" + context
	}
	return st.createAgentTaskLocked(repo, creator, prompt, a.Model, false, repo.DefaultBranch, "", a.ID, a.Type == "personal"), false
}

func (st *Store) ListAutomationTasks(automationID string, filter AgentTaskFilter) []*AgentTask {
	filter.AutomationID = automationID
	tasks, _, _ := st.ListAgentTasks(filter)
	return tasks
}
