package store

import (
	"fmt"
	"time"
)

type SecurityAdvisoryComment struct {
	ID        int       `json:"id"`
	NodeID    string    `json:"node_id"`
	AuthorID  int       `json:"author_id"`
	Body      string    `json:"body"`
	Internal  bool      `json:"internal"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (st *Store) CreateSecurityAdvisoryComment(advisoryID, authorID int, body string) *SecurityAdvisoryComment {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	advisory := st.SecurityAdvisories[advisoryID]
	if advisory == nil {
		return nil
	}
	id := st.NextSecurityAdvisoryCommentID
	st.NextSecurityAdvisoryCommentID++
	now := st.CurrentTime()
	comment := SecurityAdvisoryComment{
		ID: id, NodeID: fmt.Sprintf("GSAC_kwCN%07d", id), AuthorID: authorID, Body: body,
		Internal: advisory.PublishedAt == nil, CreatedAt: now, UpdatedAt: now,
	}
	advisory.Comments = append(advisory.Comments, comment)
	st.persistSecurityAdvisory(advisory)
	return &comment
}

func (st *Store) UpdateSecurityAdvisoryComment(advisoryID, commentID int, body string) *SecurityAdvisoryComment {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	advisory := st.SecurityAdvisories[advisoryID]
	if advisory == nil {
		return nil
	}
	for i := range advisory.Comments {
		comment := &advisory.Comments[i]
		if comment.ID == commentID {
			comment.Body = body
			comment.UpdatedAt = st.CurrentTime()
			st.persistSecurityAdvisory(advisory)
			snapshot := *comment
			return &snapshot
		}
	}
	return nil
}
