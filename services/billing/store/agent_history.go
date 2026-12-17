package store

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
)

const (
	AuditHistoryDefaultLimit = 20
	AuditHistoryMaxLimit     = 100
	auditHistoryMaxSessionID = 64
	auditHistoryMaxTool      = 32
)

var ErrAuditHistoryQuery = errors.New("历史查询参数无效")

var browserCitationPattern = regexp.MustCompile(`\s*[\[【]?KB-\d+(?::\d+)?[\]】]?`)

type AuditHistoryQuery struct {
	SessionID string
	Tool      string
	BeforeID  uint64
	Limit     int
}

// AuditHistoryItem is the stable frontend contract for one tool execution.
type AuditHistoryItem struct {
	ID             uint64          `json:"id"`
	SessionID      string          `json:"session_id"`
	WorkspaceID    uint64          `json:"workspace_id"`
	ActorSubjectID string          `json:"actor_subject_id"`
	Tool           string          `json:"tool"`
	Args           json.RawMessage `json:"args"`
	Confirmed      bool            `json:"confirmed"`
	Preview        string          `json:"preview"`
	Result         string          `json:"result"`
	Outcome        string          `json:"outcome"`
	CreatedAt      string          `json:"created_at"`
}

type AuditHistoryPage struct {
	Items        []AuditHistoryItem `json:"items"`
	HasMore      bool               `json:"has_more"`
	NextBeforeID uint64             `json:"next_before_id,omitempty"`
}

// ListWorkspaceAuditHistory returns execution records for one workspace. The
// caller must be an active member whose role can use AI (OWNER/DEVELOPER);
// BILLING_VIEWER and outsiders fail closed with ErrWorkspaceForbidden.
func (s *Store) ListWorkspaceAuditHistory(ctx context.Context, workspaceID uint64, actor string, q AuditHistoryQuery) (*AuditHistoryPage, error) {
	if _, err := s.authorizeWorkspace(ctx, nil, workspaceID, actor, func(a *WorkspaceAccess) bool { return a.CanUseAI }); err != nil {
		return nil, err
	}
	return s.listAuditHistory(ctx, q, func(db *gorm.DB) *gorm.DB {
		return db.Where("tenant_id = ?", workspaceID)
	}, false)
}

// ListSubjectAuditHistory returns the caller's own non-workspace assistant
// executions (tenant_id=0). Another buyer's rows remain out of scope even when
// they share a session_id filter.
func (s *Store) ListSubjectAuditHistory(ctx context.Context, subjectID string, q AuditHistoryQuery) (*AuditHistoryPage, error) {
	if !validSubjectID(subjectID) {
		return nil, ErrWorkspaceInvalid
	}
	return s.listAuditHistory(ctx, q, func(db *gorm.DB) *gorm.DB {
		return db.Where("tenant_id = ? AND actor_subject_id = ?", 0, subjectID)
	}, true)
}

func (s *Store) listAuditHistory(ctx context.Context, q AuditHistoryQuery, scope func(*gorm.DB) *gorm.DB, buyerView bool) (*AuditHistoryPage, error) {
	q, err := normalizeAuditHistoryQuery(q)
	if err != nil {
		return nil, err
	}
	db := scope(s.db.WithContext(ctx).Model(&AgentAuditLog{}))
	if q.SessionID != "" {
		db = db.Where("session_id = ?", q.SessionID)
	}
	if q.Tool != "" {
		db = db.Where("tool = ?", q.Tool)
	}
	if q.BeforeID > 0 {
		db = db.Where("id < ?", q.BeforeID)
	}
	var rows []AgentAuditLog
	if err := db.Order("id DESC").Limit(q.Limit + 1).Find(&rows).Error; err != nil {
		return nil, err
	}
	page := &AuditHistoryPage{Items: make([]AuditHistoryItem, 0, q.Limit)}
	if len(rows) > q.Limit {
		page.HasMore = true
		rows = rows[:q.Limit]
	}
	for _, row := range rows {
		item := auditHistoryItem(row)
		if buyerView {
			item.Preview = browserCitationPattern.ReplaceAllString(item.Preview, "")
			item.Result = browserCitationPattern.ReplaceAllString(item.Result, "")
		}
		page.Items = append(page.Items, item)
	}
	if page.HasMore && len(page.Items) > 0 {
		page.NextBeforeID = page.Items[len(page.Items)-1].ID
	}
	return page, nil
}

func normalizeAuditHistoryQuery(q AuditHistoryQuery) (AuditHistoryQuery, error) {
	q.SessionID = strings.TrimSpace(q.SessionID)
	q.Tool = strings.TrimSpace(q.Tool)
	if utf8.RuneCountInString(q.SessionID) > auditHistoryMaxSessionID || utf8.RuneCountInString(q.Tool) > auditHistoryMaxTool {
		return q, ErrAuditHistoryQuery
	}
	if q.Limit == 0 {
		q.Limit = AuditHistoryDefaultLimit
	}
	if q.Limit < 1 || q.Limit > AuditHistoryMaxLimit {
		return q, ErrAuditHistoryQuery
	}
	return q, nil
}

func auditHistoryItem(row AgentAuditLog) AuditHistoryItem {
	return AuditHistoryItem{
		ID:             row.ID,
		SessionID:      row.SessionID,
		WorkspaceID:    row.TenantID,
		ActorSubjectID: row.ActorSubjectID,
		Tool:           row.Tool,
		Args:           normalizeAuditHistoryArgs(row.Args),
		Confirmed:      row.Confirmed,
		Preview:        row.Preview,
		Result:         row.Result,
		Outcome:        auditHistoryOutcome(row),
		CreatedAt:      row.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func normalizeAuditHistoryArgs(raw string) json.RawMessage {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return json.RawMessage("{}")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &object); err != nil || object == nil {
		return json.RawMessage("null")
	}
	return json.RawMessage(raw)
}

// auditHistoryOutcome prefers the outcome persisted at write time and falls
// back for rows written before the column existed.
func auditHistoryOutcome(row AgentAuditLog) string {
	if row.Outcome != "" {
		return row.Outcome
	}
	switch {
	case row.Tool == "expire_confirmation" || row.Result == "expired":
		return "expired"
	case row.Tool == "cancel_confirmation" || row.Result == "cancelled":
		return "cancelled"
	case row.Result == "pending_confirmation":
		return "pending"
	case row.Tool == "jev_block":
		return "blocked"
	case strings.HasPrefix(row.Result, "错误："),
		strings.HasPrefix(row.Result, "操作不可执行："),
		strings.HasPrefix(row.Result, "执行失败："),
		strings.HasPrefix(row.Result, "查询失败："):
		return "failure"
	case strings.Contains(row.Guard, `"decision":"block"`), strings.Contains(row.Guard, `"decision": "block"`):
		return "blocked"
	default:
		return "success"
	}
}
