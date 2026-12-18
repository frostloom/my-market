package commerce

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/services/agent/agent"
)

const (
	ToolAddToCart        = "add_to_cart"
	ToolRequestAfterSale = "request_after_sale"

	SkillAddToCart        = "commerce.add_to_cart"
	SkillRequestAfterSale = "commerce.request_after_sale"

	ArtifactConfirmation = "commerce_confirmation"

	actionStatusPendingConfirmation = "pending_confirmation"
	actionStatusPaused              = "paused"
	actionStatusExecuting           = "executing"
	actionStatusSucceeded           = "succeeded"
	actionStatusFailed              = "failed"
	actionStatusCancelled           = "cancelled"
	actionStatusExpired             = "expired"

	cancelPolicyBeforeExecute = "cancel_before_execute"
	actionRecordTTL           = 24 * time.Hour
	actionLockTTL             = 15 * time.Second
	actionLockWait            = 10 * time.Second
)

// ActionRecord is the subagent-owned pending write action: opaque id, bound
// caller/session, resolved command, single-use confirmation token and state.
// The token never leaves the subagent.
type ActionRecord struct {
	ActionID          string         `json:"action_id"`
	Skill             string         `json:"skill"`
	Tool              string         `json:"tool"`
	SubjectID         string         `json:"subject_id"`
	SessionID         string         `json:"session_id"`
	WorkspaceID       uint64         `json:"workspace_id"`
	TaskID            string         `json:"task_id,omitempty"`
	Preview           string         `json:"preview"`
	Args              map[string]any `json:"args"`
	Token             string         `json:"token,omitempty"`
	Status            string         `json:"status"`
	CancelPolicy      string         `json:"cancel_policy"`
	ConfirmationLevel int            `json:"confirmation_level"`
	Irreversible      bool           `json:"irreversible"`
	Retryable         bool           `json:"retryable,omitempty"`
	Attempts          int            `json:"attempts,omitempty"`
	ResultMessage     string         `json:"result_message,omitempty"`
	ExpiresAt         time.Time      `json:"expires_at"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
}

// ActionStore persists subagent-owned actions and serializes decisions per
// action id across replicas.
type ActionStore interface {
	Get(ctx context.Context, actionID string) (ActionRecord, bool, error)
	Save(ctx context.Context, rec ActionRecord, ttl time.Duration) error
	Lock(ctx context.Context, actionID string) (func(), error)
}

// ActionEvent is one subagent-side action lifecycle audit record.
type ActionEvent struct {
	EventType      string
	ActionID       string
	TaskID         string
	SessionID      string
	Skill          string
	ActorSubjectID string
	WorkspaceID    uint64
	State          string
	Detail         map[string]any
	CreatedAt      time.Time
}

// EventRecorder persists subagent action lifecycle events.
type EventRecorder interface {
	RecordActionEvent(ctx context.Context, event ActionEvent) error
}

// MemoryActionStore is an in-process ActionStore for tests and local defaults.
type MemoryActionStore struct {
	mu         sync.RWMutex
	decisionMu sync.Mutex
	records    map[string]ActionRecord
}

func NewMemoryActionStore() *MemoryActionStore {
	return &MemoryActionStore{records: map[string]ActionRecord{}}
}

func (s *MemoryActionStore) Get(_ context.Context, actionID string) (ActionRecord, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.records[actionID]
	return rec, ok, nil
}

func (s *MemoryActionStore) Save(_ context.Context, rec ActionRecord, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[rec.ActionID] = rec
	return nil
}

func (s *MemoryActionStore) Lock(_ context.Context, _ string) (func(), error) {
	s.decisionMu.Lock()
	return s.decisionMu.Unlock, nil
}

// RedisActionStore shares action records and per-action decision locks across
// subagents replicas and restarts.
type RedisActionStore struct {
	rdb *goredis.Client
}

const (
	actionKeyPrefix  = "agent:commerce:action:"
	actionLockPrefix = "agent:commerce:action:lock:"
	releaseLockLua   = `if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) else return 0 end`
)

func NewRedisActionStore(rdb *goredis.Client) *RedisActionStore {
	return &RedisActionStore{rdb: rdb}
}

func (s *RedisActionStore) Get(ctx context.Context, actionID string) (ActionRecord, bool, error) {
	if s == nil || s.rdb == nil {
		return ActionRecord{}, false, errors.New("commerce action store unavailable")
	}
	raw, err := s.rdb.Get(ctx, actionKeyPrefix+actionID).Result()
	if errors.Is(err, goredis.Nil) {
		return ActionRecord{}, false, nil
	}
	if err != nil {
		return ActionRecord{}, false, err
	}
	var rec ActionRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return ActionRecord{}, false, fmt.Errorf("decode commerce action: %w", err)
	}
	return rec, true, nil
}

func (s *RedisActionStore) Save(ctx context.Context, rec ActionRecord, ttl time.Duration) error {
	if s == nil || s.rdb == nil {
		return errors.New("commerce action store unavailable")
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode commerce action: %w", err)
	}
	return s.rdb.Set(ctx, actionKeyPrefix+rec.ActionID, raw, ttl).Err()
}

func (s *RedisActionStore) Lock(ctx context.Context, actionID string) (func(), error) {
	if s == nil || s.rdb == nil {
		return nil, errors.New("commerce action store unavailable")
	}
	key := actionLockPrefix + actionID
	token := randomHex(16)
	waitUntil := time.Now().Add(actionLockWait)
	for {
		ok, err := s.rdb.SetNX(ctx, key, token, actionLockTTL).Result()
		if err != nil {
			return nil, err
		}
		if ok {
			return func() {
				releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = s.rdb.Eval(releaseCtx, releaseLockLua, []string{key}, token).Err()
			}, nil
		}
		if !time.Now().Before(waitUntil) {
			return nil, errors.New("commerce action busy")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

type addToCartInput struct {
	ProductID int64 `json:"product_id"`
	Quantity  int64 `json:"quantity"`
}

type requestAfterSaleInput struct {
	LineID   int64  `json:"line_id"`
	Quantity int64  `json:"quantity"`
	Reason   string `json:"reason"`
}

var addToCartInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"product_id", "quantity"},
	"properties": map[string]any{
		"product_id": map[string]any{"type": "integer"},
		"quantity":   map[string]any{"type": "integer"},
	},
}

var requestAfterSaleInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"line_id", "quantity", "reason"},
	"properties": map[string]any{
		"line_id":  map[string]any{"type": "integer"},
		"quantity": map[string]any{"type": "integer"},
		"reason":   map[string]any{"type": "string", "minLength": 1, "maxLength": 256},
	},
}

var confirmationOutputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required": []string{
		"summary", "action_id", "status", "expires_at",
		"cancel_policy", "confirmation_level", "irreversible", "args",
	},
	"properties": map[string]any{
		"summary":            map[string]any{"type": "string"},
		"action_id":          map[string]any{"type": "string"},
		"status":             map[string]any{"type": "string"},
		"expires_at":         map[string]any{"type": "string"},
		"cancel_policy":      map[string]any{"type": "string"},
		"confirmation_level": map[string]any{"type": "integer"},
		"irreversible":       map[string]any{"type": "boolean"},
		"args":               map[string]any{"type": "object", "additionalProperties": true},
	},
}

type confirmationOutput struct {
	Summary           string         `json:"summary"`
	ActionID          string         `json:"action_id"`
	Status            string         `json:"status"`
	ExpiresAt         string         `json:"expires_at"`
	CancelPolicy      string         `json:"cancel_policy"`
	ConfirmationLevel int            `json:"confirmation_level"`
	Irreversible      bool           `json:"irreversible"`
	Args              map[string]any `json:"args"`
}

func normalizeWriteArgs(raw json.RawMessage) (map[string]any, error) {
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, errors.New("input must be an object")
	}
	return args, nil
}

func (s *Service) HandleAddToCart(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
	if s == nil || s.tools == nil {
		return a2a.SkillResult{}, errors.New("商城子 Agent 未配置")
	}
	principal, err := commercePrincipal(ctx, req)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	var input addToCartInput
	if err := decodeStrict(req.Input, &input); err != nil {
		return userFailure("参数格式不正确")
	}
	args, err := normalizeWriteArgs(req.Input)
	if err != nil {
		return userFailure("参数格式不正确")
	}
	preview, err := agent.PreviewCommerceWrite(ctx, s.tools, principal, ToolAddToCart, args)
	if err != nil {
		return toolFailure(err)
	}
	return s.createPendingAction(ctx, req, SkillAddToCart, ToolAddToCart, principal.SubjectID, preview)
}

func (s *Service) HandleRequestAfterSale(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
	if s == nil || s.tools == nil {
		return a2a.SkillResult{}, errors.New("商城子 Agent 未配置")
	}
	principal, err := commercePrincipal(ctx, req)
	if err != nil {
		return a2a.SkillResult{}, err
	}
	var input requestAfterSaleInput
	if err := decodeStrict(req.Input, &input); err != nil {
		return userFailure("参数格式不正确")
	}
	args, err := normalizeWriteArgs(req.Input)
	if err != nil {
		return userFailure("参数格式不正确")
	}
	preview, err := agent.PreviewCommerceWrite(ctx, s.tools, principal, ToolRequestAfterSale, args)
	if err != nil {
		return toolFailure(err)
	}
	return s.createPendingAction(ctx, req, SkillRequestAfterSale, ToolRequestAfterSale, principal.SubjectID, preview)
}

func (s *Service) createPendingAction(ctx context.Context, req a2a.SkillRequest, skillID, tool, subjectID string, preview agent.CommerceWritePreview) (a2a.SkillResult, error) {
	actionID, err := newActionID()
	if err != nil {
		return a2a.SkillResult{}, err
	}
	now := s.now()
	rec := ActionRecord{
		ActionID:          actionID,
		Skill:             skillID,
		Tool:              tool,
		SubjectID:         subjectID,
		SessionID:         req.Caller.SessionID,
		WorkspaceID:       req.Caller.WorkspaceID,
		TaskID:            req.TaskID,
		Preview:           preview.Preview,
		Args:              preview.Args,
		Token:             preview.Token,
		Status:            actionStatusPendingConfirmation,
		CancelPolicy:      cancelPolicyBeforeExecute,
		ConfirmationLevel: 1,
		Irreversible:      false,
		ExpiresAt:         preview.ExpiresAt,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := s.actions.Save(ctx, rec, actionRecordTTL); err != nil {
		return userFailure("操作暂时无法保存，请稍后重试")
	}
	s.recordActionEvent(ctx, rec, "card.created", map[string]any{
		"tool":               rec.Tool,
		"confirmation_level": rec.ConfirmationLevel,
		"irreversible":       rec.Irreversible,
	})
	output := confirmationOutput{
		Summary:           rec.Preview,
		ActionID:          rec.ActionID,
		Status:            rec.Status,
		ExpiresAt:         rec.ExpiresAt.UTC().Format(time.RFC3339),
		CancelPolicy:      rec.CancelPolicy,
		ConfirmationLevel: rec.ConfirmationLevel,
		Irreversible:      rec.Irreversible,
		Args:              rec.Args,
	}
	data, err := json.Marshal(output)
	if err != nil {
		return a2a.SkillResult{}, fmt.Errorf("encode commerce confirmation: %w", err)
	}
	return a2a.SkillResult{
		State:         a2a.TaskInputRequired,
		StatusMessage: rec.Preview,
		Artifacts: []a2a.Artifact{{
			Name:     ArtifactConfirmation,
			MIMEType: "application/json",
			Data:     data,
		}},
	}, nil
}

// HandleActionDecision advances a subagent-owned action through
// confirm/cancel/pause/resume. Caller, session and workspace must match the
// action record; confirmation tokens stay inside the subagent.
func (s *Service) HandleActionDecision(ctx context.Context, caller a2a.CallerContext, req a2a.ActionDecisionRequest) (a2a.ActionDecisionResult, error) {
	if s == nil || s.actions == nil {
		return a2a.ActionDecisionResult{}, errors.New("商城子 Agent 未配置")
	}
	unlock, err := s.actions.Lock(ctx, req.ActionID)
	if err != nil {
		return a2a.ActionDecisionResult{}, err
	}
	defer unlock()
	rec, found, err := s.actions.Get(ctx, req.ActionID)
	if err != nil {
		return a2a.ActionDecisionResult{}, err
	}
	if !found || !actionOwned(rec, caller) {
		return actionResult(req.ActionID, "", a2a.ActionErrorNotFound, "没有找到对应的待确认操作"), nil
	}
	now := s.now()
	if actionExpired(rec, now) {
		rec.Status = actionStatusExpired
		rec.Retryable = false
		rec.Token = ""
		rec.UpdatedAt = now
		if err := s.actions.Save(ctx, rec, actionRecordTTL); err != nil {
			return a2a.ActionDecisionResult{}, err
		}
		s.recordActionEvent(ctx, rec, "card.expired", nil)
		return actionResult(rec.ActionID, actionStatusExpired, a2a.ActionErrorExpired, "该预览已过期，请重新提交申请"), nil
	}
	if rec.Status == actionStatusExpired {
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorExpired, "该预览已过期，请重新提交申请"), nil
	}
	switch req.Decision {
	case "confirm":
		return s.decideConfirm(ctx, &rec, caller, req, now)
	case "resume":
		return s.decideResume(ctx, &rec, caller, req, now)
	case "pause":
		return s.decidePause(ctx, &rec, now)
	case "cancel":
		return s.decideCancel(ctx, &rec, now)
	default:
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorInvalidState, "不支持的操作决策"), nil
	}
}

func (s *Service) decideConfirm(ctx context.Context, rec *ActionRecord, caller a2a.CallerContext, req a2a.ActionDecisionRequest, now time.Time) (a2a.ActionDecisionResult, error) {
	if rec.Status == actionStatusSucceeded {
		return actionResult(rec.ActionID, rec.Status, "", rec.ResultMessage), nil
	}
	if rec.Status == actionStatusPaused {
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorInvalidState, "操作已暂停，请先恢复后再确认"), nil
	}
	// pending_confirmation is the normal path; failed+retryable and executing
	// cover explicit user retry after a retryable failure or an interrupted
	// execution. The single-use confirmation token still prevents a duplicate
	// Trade write when the previous attempt reached execution.
	if rec.Status != actionStatusPendingConfirmation && rec.Status != actionStatusExecuting &&
		!(rec.Status == actionStatusFailed && rec.Retryable) {
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorInvalidState, "当前状态不能确认该操作"), nil
	}
	if result, rejected := s.checkSecondaryConfirmation(ctx, rec, req); rejected {
		return result, nil
	}
	if rec.Status == actionStatusFailed {
		rec.UpdatedAt = now
		if err := s.actions.Save(ctx, *rec, actionRecordTTL); err != nil {
			return a2a.ActionDecisionResult{}, err
		}
		s.recordActionEvent(ctx, *rec, "action.retry_requested", nil)
	}
	s.recordActionEvent(ctx, *rec, "card.confirmed", map[string]any{
		"acknowledged_irreversible": req.AcknowledgedIrreversible,
		"confirmation_level":        req.ConfirmationLevel,
	})
	return s.executeAction(ctx, rec, caller, req, now)
}

func (s *Service) decideResume(ctx context.Context, rec *ActionRecord, caller a2a.CallerContext, req a2a.ActionDecisionRequest, now time.Time) (a2a.ActionDecisionResult, error) {
	switch {
	case rec.Status == actionStatusSucceeded:
		return actionResult(rec.ActionID, rec.Status, "", rec.ResultMessage), nil
	case rec.Status == actionStatusPaused:
		rec.Status = actionStatusPendingConfirmation
		rec.UpdatedAt = now
		if err := s.actions.Save(ctx, *rec, actionRecordTTL); err != nil {
			return a2a.ActionDecisionResult{}, err
		}
		s.recordActionEvent(ctx, *rec, "card.resumed", nil)
		return actionResult(rec.ActionID, rec.Status, "", "已恢复该操作，请确认后执行。"), nil
	case rec.Status == actionStatusPendingConfirmation:
		// Idempotent resume: if the caller retries after a save/transport error,
		// returning to pending must not execute the write.
		return actionResult(rec.ActionID, rec.Status, "", "已恢复该操作，请确认后执行。"), nil
	case rec.Status == actionStatusFailed && rec.Retryable:
		if result, rejected := s.checkSecondaryConfirmation(ctx, rec, req); rejected {
			return result, nil
		}
		rec.UpdatedAt = now
		if err := s.actions.Save(ctx, *rec, actionRecordTTL); err != nil {
			return a2a.ActionDecisionResult{}, err
		}
		s.recordActionEvent(ctx, *rec, "action.retry_requested", nil)
		s.recordActionEvent(ctx, *rec, "card.resumed", nil)
		return s.executeAction(ctx, rec, caller, req, now)
	default:
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorInvalidState, "当前状态不能恢复该操作"), nil
	}
}

func (s *Service) decidePause(ctx context.Context, rec *ActionRecord, now time.Time) (a2a.ActionDecisionResult, error) {
	if rec.Status == actionStatusPaused {
		return actionResult(rec.ActionID, rec.Status, "", "已暂停该操作，恢复前不会执行。"), nil
	}
	if rec.Status != actionStatusPendingConfirmation {
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorInvalidState, "当前状态不能暂停该操作"), nil
	}
	rec.Status = actionStatusPaused
	rec.UpdatedAt = now
	if err := s.actions.Save(ctx, *rec, actionRecordTTL); err != nil {
		return a2a.ActionDecisionResult{}, err
	}
	s.recordActionEvent(ctx, *rec, "card.paused", nil)
	return actionResult(rec.ActionID, rec.Status, "", "已暂停该操作，恢复前不会执行。"), nil
}

func (s *Service) decideCancel(ctx context.Context, rec *ActionRecord, now time.Time) (a2a.ActionDecisionResult, error) {
	switch rec.Status {
	case actionStatusExecuting:
		s.recordActionEvent(ctx, *rec, "action.cancel_rejected", nil)
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorCancelRejected, "操作正在执行，暂时不能取消"), nil
	case actionStatusPendingConfirmation, actionStatusPaused, actionStatusFailed:
		if rec.Status == actionStatusFailed && !rec.Retryable {
			return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorInvalidState, "当前状态不能取消该操作"), nil
		}
		rec.Status = actionStatusCancelled
		rec.Retryable = false
		rec.Token = ""
		rec.ResultMessage = "好的，已取消本次操作，没有做任何改动。"
		rec.UpdatedAt = now
		if err := s.actions.Save(ctx, *rec, actionRecordTTL); err != nil {
			return a2a.ActionDecisionResult{}, err
		}
		s.recordActionEvent(ctx, *rec, "card.cancelled", nil)
		return actionResult(rec.ActionID, rec.Status, "", rec.ResultMessage), nil
	case actionStatusCancelled:
		return actionResult(rec.ActionID, rec.Status, "", rec.ResultMessage), nil
	case actionStatusExpired:
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorExpired, "该预览已过期，请重新提交申请"), nil
	default:
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorInvalidState, "当前状态不能取消该操作"), nil
	}
}

func (s *Service) checkSecondaryConfirmation(ctx context.Context, rec *ActionRecord, req a2a.ActionDecisionRequest) (a2a.ActionDecisionResult, bool) {
	if !rec.Irreversible && rec.ConfirmationLevel < 2 {
		return a2a.ActionDecisionResult{}, false
	}
	level := rec.ConfirmationLevel
	if level < 2 {
		level = 2
	}
	if req.AcknowledgedIrreversible && req.ConfirmationLevel >= level {
		s.recordActionEvent(ctx, *rec, "card.secondary_confirmed", map[string]any{
			"confirmation_level": req.ConfirmationLevel,
		})
		return a2a.ActionDecisionResult{}, false
	}
	s.recordActionEvent(ctx, *rec, "action.secondary_confirmation_rejected", map[string]any{
		"required_level": level,
	})
	return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorConfirmationRequired, "该操作不可逆，请完成二次确认后再提交"), true
}

func (s *Service) executeAction(ctx context.Context, rec *ActionRecord, caller a2a.CallerContext, req a2a.ActionDecisionRequest, now time.Time) (a2a.ActionDecisionResult, error) {
	if _, ok := a2a.BuyerTokenFromContext(ctx); !ok {
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorBuyerRequired, "这项操作需要你以商城买家的身份登录后再试；当前会话没有可验证的买家身份。"), nil
	}
	principal, err := commercePrincipal(ctx, a2a.SkillRequest{Caller: caller})
	if err != nil {
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorBuyerRequired, "这项操作需要你以商城买家的身份登录后再试；当前会话没有可验证的买家身份。"), nil
	}
	rec.Status = actionStatusExecuting
	rec.Retryable = false
	rec.ResultMessage = ""
	rec.Attempts++
	rec.UpdatedAt = now
	if err := s.actions.Save(ctx, *rec, actionRecordTTL); err != nil {
		return a2a.ActionDecisionResult{}, err
	}
	s.recordActionEvent(ctx, *rec, "action.executing", map[string]any{
		"attempts":           rec.Attempts,
		"confirmation_level": req.ConfirmationLevel,
	})
	result, err := agent.ConfirmCommerceWrite(ctx, s.tools, principal, rec.Tool, rec.Token, rec.Args)
	if err != nil {
		retryable := isRetryableCommerceError(err)
		message := agent.CommerceErrorReply(err)
		if retryable {
			message = "执行失败：" + message
		}
		rec.Status = actionStatusFailed
		rec.Retryable = retryable
		rec.ResultMessage = message
		if !retryable {
			rec.Token = ""
		}
		rec.UpdatedAt = s.now()
		if saveErr := s.actions.Save(ctx, *rec, actionRecordTTL); saveErr != nil {
			return a2a.ActionDecisionResult{}, saveErr
		}
		s.recordActionEvent(ctx, *rec, "action.failed", map[string]any{"retryable": retryable})
		return actionResult(rec.ActionID, actionStatusFailed, "", message), nil
	}
	rec.Status = actionStatusSucceeded
	rec.Retryable = false
	rec.ResultMessage = result
	rec.Token = ""
	rec.UpdatedAt = s.now()
	if err := s.actions.Save(ctx, *rec, actionRecordTTL); err != nil {
		return a2a.ActionDecisionResult{}, err
	}
	s.recordActionEvent(ctx, *rec, "action.succeeded", nil)
	return actionResult(rec.ActionID, actionStatusSucceeded, "", result), nil
}

func isRetryableCommerceError(err error) bool {
	for _, terminal := range []error{
		agent.ErrConfirmationTokenExpired,
		agent.ErrConfirmationTokenUsed,
		agent.ErrConfirmationTokenMismatch,
		agent.ErrConfirmationTokenForeign,
		agent.ErrConfirmationTokenRequired,
		agent.ErrCartVersionChanged,
		agent.ErrConfirmationConsumed,
	} {
		if errors.Is(err, terminal) {
			return false
		}
	}
	return true
}

func actionOwned(rec ActionRecord, caller a2a.CallerContext) bool {
	if rec.SubjectID == "" || rec.SubjectID != caller.SubjectID {
		return false
	}
	if rec.SessionID != "" && rec.SessionID != caller.SessionID {
		return false
	}
	return rec.WorkspaceID == caller.WorkspaceID
}

func actionExpired(rec ActionRecord, now time.Time) bool {
	if rec.ExpiresAt.IsZero() || !now.After(rec.ExpiresAt) {
		return false
	}
	switch rec.Status {
	case actionStatusSucceeded, actionStatusCancelled, actionStatusExpired:
		return false
	default:
		return true
	}
}

func actionResult(actionID, state, errorCode, message string) a2a.ActionDecisionResult {
	return a2a.ActionDecisionResult{
		ActionID:      actionID,
		State:         state,
		StatusMessage: message,
		ErrorCode:     errorCode,
	}
}

func (s *Service) recordActionEvent(ctx context.Context, rec ActionRecord, eventType string, detail map[string]any) {
	if s.events == nil {
		return
	}
	if detail == nil {
		detail = map[string]any{}
	}
	if _, ok := detail["tool"]; !ok {
		detail["tool"] = rec.Tool
	}
	if _, ok := detail["status"]; !ok {
		detail["status"] = rec.Status
	}
	_ = s.events.RecordActionEvent(ctx, ActionEvent{
		EventType:      eventType,
		ActionID:       rec.ActionID,
		TaskID:         rec.TaskID,
		SessionID:      rec.SessionID,
		Skill:          rec.Skill,
		ActorSubjectID: rec.SubjectID,
		WorkspaceID:    rec.WorkspaceID,
		State:          rec.Status,
		Detail:         detail,
		CreatedAt:      time.Now(),
	})
}

func newActionID() (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "act_" + hex.EncodeToString(buf), nil
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return strings.ReplaceAll(time.Now().Format("150405.000000000"), ".", "")
	}
	return hex.EncodeToString(buf)
}
