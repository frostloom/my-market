package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm/clause"
)

const (
	AgentActionEventDefaultLimit = 50
	AgentActionEventMaxLimit     = 200
)

var (
	ErrAgentTaskNotFound     = errors.New("agent task not found")
	ErrAgentActionEventQuery = errors.New("审计事件查询参数无效")
)

// AgentTask persists the latest state of one multi-step agent task.
type AgentTask struct {
	ID             uint64 `gorm:"primaryKey"`
	TaskID         string `gorm:"size:64;not null;uniqueIndex:uk_agent_task_id"`
	ContextID      string `gorm:"size:64;not null;default:''"`
	SessionID      string `gorm:"size:64;not null;default:'';index:idx_agent_task_session"`
	WorkspaceID    uint64 `gorm:"not null;default:0;index:idx_agent_task_workspace"`
	ActorSubjectID string `gorm:"size:64;not null;default:''"`
	Source         string `gorm:"size:32;not null;default:''"`
	AgentID        string `gorm:"size:64;not null;default:''"`
	Skill          string `gorm:"size:64;not null;default:''"`
	State          string `gorm:"size:32;not null;default:''"`
	StatusMessage  string `gorm:"type:text"`
	ArtifactsJSON  string `gorm:"type:text"`
	ErrorJSON      string `gorm:"type:text"`
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (AgentTask) TableName() string { return "agent_tasks" }

// AgentActionEvent is one append-only audit event emitted during agent work.
type AgentActionEvent struct {
	ID             uint64    `gorm:"primaryKey"`
	EventType      string    `gorm:"size:64;not null;index:idx_event_type_created,priority:1"`
	SessionID      string    `gorm:"size:64;not null;default:'';index:idx_event_session"`
	TaskID         string    `gorm:"size:64;not null;default:'';index:idx_event_task"`
	ActionID       string    `gorm:"size:64;not null;default:'';index:idx_event_action"`
	AgentID        string    `gorm:"size:64;not null;default:''"`
	Skill          string    `gorm:"size:64;not null;default:''"`
	ActorSubjectID string    `gorm:"size:64;not null;default:''"`
	WorkspaceID    uint64    `gorm:"not null;default:0"`
	State          string    `gorm:"size:32;not null;default:''"`
	DetailJSON     string    `gorm:"type:text"`
	CreatedAt      time.Time `gorm:"index:idx_event_type_created,priority:2"`
}

func (AgentActionEvent) TableName() string { return "agent_action_events" }

type AgentTaskRecord struct {
	TaskID         string
	ContextID      string
	SessionID      string
	WorkspaceID    uint64
	ActorSubjectID string
	Source         string
	AgentID        string
	Skill          string
	State          string
	StatusMessage  string
	ArtifactsJSON  string
	ErrorJSON      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type AgentActionEventRecord struct {
	EventType      string
	SessionID      string
	TaskID         string
	ActionID       string
	AgentID        string
	Skill          string
	ActorSubjectID string
	WorkspaceID    uint64
	State          string
	DetailJSON     string
	CreatedAt      time.Time
}

type AgentActionEventQuery struct {
	SessionID   string
	TaskID      string
	ActionID    string
	AgentID     string
	EventType   string
	WorkspaceID uint64
	BeforeID    uint64
	Limit       int
}

type AgentActionEventItem struct {
	ID             uint64          `json:"id"`
	EventType      string          `json:"event_type"`
	SessionID      string          `json:"session_id"`
	TaskID         string          `json:"task_id"`
	ActionID       string          `json:"action_id"`
	AgentID        string          `json:"agent_id"`
	Skill          string          `json:"skill"`
	ActorSubjectID string          `json:"actor_subject_id"`
	WorkspaceID    uint64          `json:"workspace_id"`
	State          string          `json:"state"`
	Detail         json.RawMessage `json:"detail"`
	CreatedAt      string          `json:"created_at"`
}

type AgentActionEventPage struct {
	Items        []AgentActionEventItem `json:"items"`
	HasMore      bool                   `json:"has_more"`
	NextBeforeID uint64                 `json:"next_before_id,omitempty"`
}

// SaveAgentTask upserts a task by task_id while preserving the original created_at.
func (s *Store) SaveAgentTask(ctx context.Context, rec AgentTaskRecord) error {
	now := time.Now()
	createdAt := rec.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	row := AgentTask{
		TaskID:         rec.TaskID,
		ContextID:      rec.ContextID,
		SessionID:      rec.SessionID,
		WorkspaceID:    rec.WorkspaceID,
		ActorSubjectID: rec.ActorSubjectID,
		Source:         rec.Source,
		AgentID:        rec.AgentID,
		Skill:          rec.Skill,
		State:          rec.State,
		StatusMessage:  rec.StatusMessage,
		ArtifactsJSON:  rec.ArtifactsJSON,
		ErrorJSON:      rec.ErrorJSON,
		CreatedAt:      createdAt,
		UpdatedAt:      now,
	}
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "task_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"context_id", "session_id", "workspace_id", "actor_subject_id", "source", "agent_id", "skill",
			"state", "status_message", "artifacts_json", "error_json", "updated_at",
		}),
	}).Create(&row).Error
}

func (s *Store) GetAgentTask(ctx context.Context, taskID string) (*AgentTaskRecord, error) {
	var row AgentTask
	res := s.db.WithContext(ctx).Where("task_id = ?", taskID).Limit(1).Find(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrAgentTaskNotFound
	}
	return &AgentTaskRecord{
		TaskID:         row.TaskID,
		ContextID:      row.ContextID,
		SessionID:      row.SessionID,
		WorkspaceID:    row.WorkspaceID,
		ActorSubjectID: row.ActorSubjectID,
		Source:         row.Source,
		AgentID:        row.AgentID,
		Skill:          row.Skill,
		State:          row.State,
		StatusMessage:  row.StatusMessage,
		ArtifactsJSON:  row.ArtifactsJSON,
		ErrorJSON:      row.ErrorJSON,
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
	}, nil
}

// AppendAgentActionEvent stores one audit event. Invalid detail JSON is stored as empty.
func (s *Store) AppendAgentActionEvent(ctx context.Context, rec AgentActionEventRecord) error {
	detail := strings.TrimSpace(rec.DetailJSON)
	if detail == "" || !json.Valid([]byte(detail)) {
		detail = ""
	}
	createdAt := rec.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	row := AgentActionEvent{
		EventType:      rec.EventType,
		SessionID:      rec.SessionID,
		TaskID:         rec.TaskID,
		ActionID:       rec.ActionID,
		AgentID:        rec.AgentID,
		Skill:          rec.Skill,
		ActorSubjectID: rec.ActorSubjectID,
		WorkspaceID:    rec.WorkspaceID,
		State:          rec.State,
		DetailJSON:     detail,
		CreatedAt:      createdAt,
	}
	return s.db.WithContext(ctx).Create(&row).Error
}

func (s *Store) ListAgentActionEvents(ctx context.Context, q AgentActionEventQuery) (*AgentActionEventPage, error) {
	q, err := normalizeAgentActionEventQuery(q)
	if err != nil {
		return nil, err
	}
	db := s.db.WithContext(ctx).Model(&AgentActionEvent{})
	if q.SessionID != "" {
		db = db.Where("session_id = ?", q.SessionID)
	}
	if q.TaskID != "" {
		db = db.Where("task_id = ?", q.TaskID)
	}
	if q.ActionID != "" {
		db = db.Where("action_id = ?", q.ActionID)
	}
	if q.AgentID != "" {
		db = db.Where("agent_id = ?", q.AgentID)
	}
	if q.EventType != "" {
		db = db.Where("event_type = ?", q.EventType)
	}
	if q.WorkspaceID > 0 {
		db = db.Where("workspace_id = ?", q.WorkspaceID)
	}
	if q.BeforeID > 0 {
		db = db.Where("id < ?", q.BeforeID)
	}
	var rows []AgentActionEvent
	if err := db.Order("id DESC").Limit(q.Limit + 1).Find(&rows).Error; err != nil {
		return nil, err
	}
	page := &AgentActionEventPage{Items: make([]AgentActionEventItem, 0, q.Limit)}
	if len(rows) > q.Limit {
		page.HasMore = true
		rows = rows[:q.Limit]
	}
	for _, row := range rows {
		page.Items = append(page.Items, AgentActionEventItem{
			ID:             row.ID,
			EventType:      row.EventType,
			SessionID:      row.SessionID,
			TaskID:         row.TaskID,
			ActionID:       row.ActionID,
			AgentID:        row.AgentID,
			Skill:          row.Skill,
			ActorSubjectID: row.ActorSubjectID,
			WorkspaceID:    row.WorkspaceID,
			State:          row.State,
			Detail:         agentActionEventDetail(row.DetailJSON),
			CreatedAt:      row.CreatedAt.UTC().Format(time.RFC3339Nano),
		})
	}
	if page.HasMore && len(page.Items) > 0 {
		page.NextBeforeID = page.Items[len(page.Items)-1].ID
	}
	return page, nil
}

func normalizeAgentActionEventQuery(q AgentActionEventQuery) (AgentActionEventQuery, error) {
	q.SessionID = strings.TrimSpace(q.SessionID)
	q.TaskID = strings.TrimSpace(q.TaskID)
	q.ActionID = strings.TrimSpace(q.ActionID)
	q.AgentID = strings.TrimSpace(q.AgentID)
	q.EventType = strings.TrimSpace(q.EventType)
	for _, value := range []string{q.SessionID, q.TaskID, q.ActionID, q.AgentID, q.EventType} {
		if utf8.RuneCountInString(value) > 64 {
			return q, ErrAgentActionEventQuery
		}
	}
	if q.Limit == 0 {
		q.Limit = AgentActionEventDefaultLimit
	}
	if q.Limit < 1 || q.Limit > AgentActionEventMaxLimit {
		return q, ErrAgentActionEventQuery
	}
	return q, nil
}

func agentActionEventDetail(raw string) json.RawMessage {
	raw = strings.TrimSpace(raw)
	if raw == "" || !json.Valid([]byte(raw)) {
		return json.RawMessage("null")
	}
	return json.RawMessage(raw)
}
