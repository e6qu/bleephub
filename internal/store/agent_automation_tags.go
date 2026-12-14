package store

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	ErrAutomationTagNotFound = errors.New("Automation or tag not found")
	ErrAutomationTagConflict = errors.New("Automation tag has changed")
	ErrAutomationTagLimit    = errors.New("Detach the current automation tag first")
	ErrAutomationTagScope    = errors.New("Automation and tag ownership scopes do not match")
)

type AgentAutomationTag struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Version     string    `json:"version"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`

	RepoID     int    `json:"-"`
	CreatorID  int    `json:"-"`
	Key        string `json:"-"`
	Scope      string `json:"-"`
	ScopeOwner int    `json:"-"`
	DeletedBy  int    `json:"-"`
}

// Persist records the private catalog metadata alongside the public fields.
type automationTagRecord struct {
	AgentAutomationTag
	RepoID     int
	CreatorID  int
	Key        string
	Scope      string
	ScopeOwner int
	DeletedBy  int
}

func (tag AgentAutomationTag) record() automationTagRecord {
	return automationTagRecord{tag, tag.RepoID, tag.CreatorID, tag.Key, tag.Scope, tag.ScopeOwner, tag.DeletedBy}
}

func (st *Store) loadAgentAutomationTag(record automationTagRecord) {
	tag := record.AgentAutomationTag
	tag.RepoID, tag.CreatorID, tag.Key = record.RepoID, record.CreatorID, record.Key
	tag.Scope, tag.ScopeOwner, tag.DeletedBy = record.Scope, record.ScopeOwner, record.DeletedBy
	st.AgentAutomationTags[tag.ID] = tag
}

func (tag AgentAutomationTag) visible(repoID, viewerID int) bool {
	return tag.RepoID == repoID && tag.DeletedBy == 0 &&
		(tag.ScopeOwner == 0 || tag.ScopeOwner == viewerID)
}

func (st *Store) ListAgentAutomationTags(repoID, viewerID int) []AgentAutomationTag {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	out := make([]AgentAutomationTag, 0)
	for _, tag := range st.AgentAutomationTags {
		if tag.visible(repoID, viewerID) {
			out = append(out, tag)
		}
	}
	slices.SortFunc(out, func(a, b AgentAutomationTag) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func (st *Store) GetAgentAutomationTag(repoID, viewerID int, id string) (AgentAutomationTag, bool) {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	tag := st.AgentAutomationTags[id]
	return tag, tag.visible(repoID, viewerID)
}

func (st *Store) CreateAgentAutomationTag(repoID, viewerID int, name, description, key string) (AgentAutomationTag, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	if st.Repos[repoID] == nil {
		return AgentAutomationTag{}, ErrAutomationTagNotFound
	}
	for _, tag := range st.AgentAutomationTags {
		if tag.RepoID == repoID && tag.CreatorID == viewerID && tag.Key == key {
			if tag.DeletedBy != 0 {
				return AgentAutomationTag{}, ErrAutomationTagConflict
			}
			if !tag.visible(repoID, viewerID) {
				return AgentAutomationTag{}, ErrAutomationTagNotFound
			}
			return tag, nil
		}
	}
	now := st.CurrentTime()
	tag := AgentAutomationTag{ID: uuid.NewString(), Name: name, Description: description,
		Version: uuid.NewString(), CreatedAt: now, UpdatedAt: now, RepoID: repoID, CreatorID: viewerID, Key: key}
	st.saveAgentAutomationTagLocked(tag)
	return tag, nil
}

func (st *Store) saveAgentAutomationTagLocked(tag AgentAutomationTag) {
	if st.Persist != nil {
		st.Persist.MustPut("agent_automation_tags", tag.ID, tag.record())
	}
	st.AgentAutomationTags[tag.ID] = tag
}

// UpdateAgentAutomationTag compares the catalog version before applying an edit
// or removing all tag memberships in the same transaction as deletion.
func (st *Store) UpdateAgentAutomationTag(repoID, viewerID int, id, expected string, name, description *string, remove bool) (AgentAutomationTag, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	tag := st.AgentAutomationTags[id]
	if remove && tag.RepoID == repoID && tag.DeletedBy != 0 && (tag.DeletedBy == viewerID || tag.CreatorID == viewerID) {
		if tag.Version == expected {
			return tag, nil
		}
		return AgentAutomationTag{}, ErrAutomationTagConflict
	}
	if !tag.visible(repoID, viewerID) {
		return AgentAutomationTag{}, ErrAutomationTagNotFound
	}
	if tag.Version != expected {
		return AgentAutomationTag{}, ErrAutomationTagConflict
	}
	if remove {
		tag.DeletedBy = viewerID
		batch := NewPersistBatch(st.Persist)
		batch.Put("agent_automation_tags", id, tag.record())
		var changed []*AgentAutomation
		for _, current := range st.AgentAutomations {
			if current.RepoID != repoID || current.TagID != id {
				continue
			}
			next := *current
			next.TagID, next.TagMembershipVersion = "", uuid.NewString()
			batch.Put("agent_automations", next.ID, &next)
			changed = append(changed, &next)
		}
		if err := batch.Commit(); err != nil {
			panic(&PersistenceFailure{Op: "batch", Bucket: "agent_automation_tags", Err: err})
		}
		st.AgentAutomationTags[id] = tag
		for _, next := range changed {
			st.AgentAutomations[next.ID] = next
		}
		return tag, nil
	}
	if name != nil {
		tag.Name = *name
	}
	if description != nil {
		tag.Description = *description
	}
	tag.Version, tag.UpdatedAt = uuid.NewString(), st.CurrentTime()
	st.saveAgentAutomationTagLocked(tag)
	return tag, nil
}

type AgentAutomationTagMembership struct {
	AutomationID      string   `json:"automation_id"`
	TagIDs            []string `json:"tag_ids"`
	UnavailableTagIDs []string `json:"unavailable_tag_ids"`
	Version           string   `json:"version"`
}

func (st *Store) AgentAutomationTagMembership(a *AgentAutomation, viewerID int) AgentAutomationTagMembership {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	return st.agentAutomationTagMembershipLocked(a, viewerID)
}

func (a *AgentAutomation) MembershipVersion() string {
	if a.TagMembershipVersion == "" {
		return a.ID
	}
	return a.TagMembershipVersion
}

func (st *Store) agentAutomationTagMembershipLocked(a *AgentAutomation, viewerID int) AgentAutomationTagMembership {
	out := AgentAutomationTagMembership{AutomationID: a.ID, TagIDs: []string{},
		UnavailableTagIDs: []string{}, Version: a.MembershipVersion()}
	if a.TagID != "" {
		if st.AgentAutomationTags[a.TagID].visible(a.RepoID, viewerID) {
			out.TagIDs = append(out.TagIDs, a.TagID)
		} else {
			out.UnavailableTagIDs = append(out.UnavailableTagIDs, a.TagID)
		}
	}
	return out
}

func (st *Store) ChangeAgentAutomationTagMembership(repoID, viewerID int, automationID, tagID, expected string, attach bool) (AgentAutomationTagMembership, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	a := st.AgentAutomations[automationID]
	if a == nil || a.RepoID != repoID || a.Type == "personal" && a.CreatorID != viewerID {
		return AgentAutomationTagMembership{}, ErrAutomationTagNotFound
	}
	if a.MembershipVersion() != expected {
		return AgentAutomationTagMembership{}, ErrAutomationTagConflict
	}
	tag := st.AgentAutomationTags[tagID]
	if attach {
		if !tag.visible(repoID, viewerID) {
			return AgentAutomationTagMembership{}, ErrAutomationTagNotFound
		}
		if a.TagID != "" && a.TagID != tagID {
			return AgentAutomationTagMembership{}, ErrAutomationTagLimit
		}
		owner := 0
		if a.Type == "personal" {
			owner = a.CreatorID
		}
		if tag.Scope != "" && (tag.Scope != a.Type || tag.ScopeOwner != owner) {
			return AgentAutomationTagMembership{}, ErrAutomationTagScope
		}
		tag.Scope, tag.ScopeOwner = a.Type, owner
	}
	if attach == (a.TagID == tagID) {
		return st.agentAutomationTagMembershipLocked(a, viewerID), nil
	}
	next := *a
	next.TagID, next.TagMembershipVersion = "", uuid.NewString()
	batch := NewPersistBatch(st.Persist)
	if attach {
		next.TagID = tagID
		batch.Put("agent_automation_tags", tagID, tag.record())
	}
	batch.Put("agent_automations", next.ID, &next)
	if err := batch.Commit(); err != nil {
		panic(&PersistenceFailure{Op: "batch", Bucket: "agent_automations", Err: err})
	}
	if attach {
		st.AgentAutomationTags[tagID] = tag
	}
	st.AgentAutomations[next.ID] = &next
	return st.agentAutomationTagMembershipLocked(&next, viewerID), nil
}
