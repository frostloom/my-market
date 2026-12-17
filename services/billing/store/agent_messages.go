package store

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
)

const (
	MessageRoleUser      = "user"
	MessageRoleAssistant = "assistant"

	MessageHistoryDefaultLimit = 20
	MessageHistoryMaxLimit     = 100
	messageHistoryMaxSessionID = 64
)

var ErrMessageHistoryQuery = errors.New("消息历史查询参数无效")

// AgentMessage is one long-term archived conversation message. Redis keeps the
// hot session window; this table keeps the complete dialogue beyond its TTL.
// TableName fixes the gorm plural to match scripts/schema.sql.
type AgentMessage struct {
	ID             uint64    `gorm:"primaryKey;index:idx_msg_actor_id,priority:2"`
	SessionID      string    `gorm:"size:64;not null;index:idx_msg_session"`
	TenantID       uint64    `gorm:"not null;index:idx_msg_tenant_id,priority:1"`
	ActorSubjectID string    `gorm:"size:64;not null;default:'';index:idx_msg_actor_id,priority:1"`
	Role           string    `gorm:"size:16;not null"`
	Content        string    `gorm:"type:text;not null"`
	CreatedAt      time.Time `gorm:"index:idx_msg_tenant_id,priority:2"`
}

func (AgentMessage) TableName() string { return "agent_messages" }

// AgentMessageEntry is one message appended by the chat turn.
type AgentMessageEntry struct {
	Role    string
	Content string
}

type MessageHistoryQuery struct {
	SessionID string
	Role      string
	BeforeID  uint64
	Limit     int
}

type MessageHistoryItem struct {
	ID             uint64 `json:"id"`
	SessionID      string `json:"session_id"`
	WorkspaceID    uint64 `json:"workspace_id"`
	ActorSubjectID string `json:"actor_subject_id"`
	Role           string `json:"role"`
	Content        string `json:"content"`
	CreatedAt      string `json:"created_at"`
}

type MessageHistoryPage struct {
	Items        []MessageHistoryItem `json:"items"`
	HasMore      bool                 `json:"has_more"`
	NextBeforeID uint64               `json:"next_before_id,omitempty"`
}

// AppendAgentMessages stores a completed turn's messages in order.
func (s *Store) AppendAgentMessages(ctx context.Context, sessionID string, tenantID uint64, actorSubjectID string, entries []AgentMessageEntry) error {
	if len(entries) == 0 {
		return nil
	}
	now := time.Now()
	rows := make([]AgentMessage, 0, len(entries))
	for _, entry := range entries {
		rows = append(rows, AgentMessage{
			SessionID: sessionID, TenantID: tenantID, ActorSubjectID: actorSubjectID,
			Role: entry.Role, Content: entry.Content, CreatedAt: now,
		})
	}
	return s.db.WithContext(ctx).Create(&rows).Error
}

// ListWorkspaceMessageHistory returns archived messages for one workspace.
// Authorization matches execution history: active OWNER/DEVELOPER members can
// read; BILLING_VIEWER and outsiders fail closed.
func (s *Store) ListWorkspaceMessageHistory(ctx context.Context, workspaceID uint64, actor string, q MessageHistoryQuery) (*MessageHistoryPage, error) {
	if _, err := s.authorizeWorkspace(ctx, nil, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanUseAI }); err != nil {
		return nil, err
	}
	return s.listMessageHistory(ctx, q, func(db *gorm.DB) *gorm.DB {
		return db.Where("tenant_id = ?", workspaceID)
	}, false)
}

// ListSubjectMessageHistory returns the caller's own non-workspace messages.
func (s *Store) ListSubjectMessageHistory(ctx context.Context, subjectID string, q MessageHistoryQuery) (*MessageHistoryPage, error) {
	if !validSubjectID(subjectID) {
		return nil, ErrWorkspaceInvalid
	}
	return s.listMessageHistory(ctx, q, func(db *gorm.DB) *gorm.DB {
		return db.Where("tenant_id = ? AND actor_subject_id = ?", 0, subjectID)
	}, true)
}

func (s *Store) listMessageHistory(ctx context.Context, q MessageHistoryQuery, scope func(*gorm.DB) *gorm.DB, buyerView bool) (*MessageHistoryPage, error) {
	q, err := normalizeMessageHistoryQuery(q)
	if err != nil {
		return nil, err
	}
	db := scope(s.db.WithContext(ctx).Model(&AgentMessage{}))
	if q.SessionID != "" {
		db = db.Where("session_id = ?", q.SessionID)
	}
	if q.Role != "" {
		db = db.Where("role = ?", q.Role)
	}
	if q.BeforeID > 0 {
		db = db.Where("id < ?", q.BeforeID)
	}
	var rows []AgentMessage
	if err := db.Order("id DESC").Limit(q.Limit + 1).Find(&rows).Error; err != nil {
		return nil, err
	}
	page := &MessageHistoryPage{Items: make([]MessageHistoryItem, 0, q.Limit)}
	if len(rows) > q.Limit {
		page.HasMore = true
		rows = rows[:q.Limit]
	}
	for _, row := range rows {
		content := row.Content
		if buyerView {
			content = browserCitationPattern.ReplaceAllString(content, "")
		}
		page.Items = append(page.Items, MessageHistoryItem{
			ID:             row.ID,
			SessionID:      row.SessionID,
			WorkspaceID:    row.TenantID,
			ActorSubjectID: row.ActorSubjectID,
			Role:           row.Role,
			Content:        content,
			CreatedAt:      row.CreatedAt.UTC().Format(time.RFC3339Nano),
		})
	}
	if page.HasMore && len(page.Items) > 0 {
		page.NextBeforeID = page.Items[len(page.Items)-1].ID
	}
	return page, nil
}

func normalizeMessageHistoryQuery(q MessageHistoryQuery) (MessageHistoryQuery, error) {
	q.SessionID = strings.TrimSpace(q.SessionID)
	q.Role = strings.TrimSpace(q.Role)
	if utf8.RuneCountInString(q.SessionID) > messageHistoryMaxSessionID {
		return q, ErrMessageHistoryQuery
	}
	switch q.Role {
	case "", MessageRoleUser, MessageRoleAssistant:
	default:
		return q, ErrMessageHistoryQuery
	}
	if q.Limit == 0 {
		q.Limit = MessageHistoryDefaultLimit
	}
	if q.Limit < 1 || q.Limit > MessageHistoryMaxLimit {
		return q, ErrMessageHistoryQuery
	}
	return q, nil
}
