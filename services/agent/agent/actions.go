package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/services/billing/store"
)

const (
	actionStatusPendingConfirmation = "pending_confirmation"
	actionStatusPaused              = "paused"
	actionStatusExecuting           = "executing"
	actionStatusSucceeded           = "succeeded"
	actionStatusFailed              = "failed"
	actionStatusCancelled           = "cancelled"
	actionStatusExpired             = "expired"
	actionStatusCancelling          = "cancelling"
	actionStatusCancelRejected      = "cancel_rejected"
	actionStatusCompensating        = "compensating"
	actionStatusCompensated         = "compensated"
	actionStatusCompensationFailed  = "compensation_failed"

	cancelPolicyBeforeExecute = "cancel_before_execute"
)

type actionPolicy struct {
	Subagent          string
	DisplayName       string
	CancelPolicy      string
	ConfirmationLevel int
	Irreversible      bool
}

func actionPolicyFor(tool string) actionPolicy {
	switch tool {
	case commerceAddToCart:
		return actionPolicy{Subagent: "commerce", DisplayName: "加入购物车", CancelPolicy: cancelPolicyBeforeExecute, ConfirmationLevel: 1}
	case commerceBatchAddToCart:
		return actionPolicy{Subagent: "commerce", DisplayName: "批量加入购物车", CancelPolicy: cancelPolicyBeforeExecute, ConfirmationLevel: 1}
	case commerceRequestAfterSale:
		return actionPolicy{Subagent: "commerce", DisplayName: "提交售后申请", CancelPolicy: cancelPolicyBeforeExecute, ConfirmationLevel: 1}
	case "refund_recharge":
		return actionPolicy{Subagent: "billing", DisplayName: "账户退款", CancelPolicy: cancelPolicyBeforeExecute, ConfirmationLevel: 2, Irreversible: true}
	case "recharge":
		return actionPolicy{Subagent: "billing", DisplayName: "账户充值", CancelPolicy: cancelPolicyBeforeExecute, ConfirmationLevel: 1}
	case "subscribe_plan":
		return actionPolicy{Subagent: "billing", DisplayName: "开通套餐", CancelPolicy: cancelPolicyBeforeExecute, ConfirmationLevel: 1}
	case "change_plan":
		return actionPolicy{Subagent: "billing", DisplayName: "变更套餐", CancelPolicy: cancelPolicyBeforeExecute, ConfirmationLevel: 1}
	case "cancel_subscription":
		return actionPolicy{Subagent: "billing", DisplayName: "退订套餐", CancelPolicy: cancelPolicyBeforeExecute, ConfirmationLevel: 1}
	default:
		return actionPolicy{Subagent: "agent", DisplayName: tool, CancelPolicy: cancelPolicyBeforeExecute, ConfirmationLevel: 1}
	}
}

func visibleStateFor(state string) string {
	switch state {
	case actionStatusPendingConfirmation:
		return "awaiting_confirmation"
	case actionStatusPaused:
		return "paused"
	case actionStatusExecuting, actionStatusCancelling, actionStatusCompensating:
		return "running"
	case actionStatusSucceeded, actionStatusCompensated:
		return "succeeded"
	case actionStatusCancelled:
		return "cancelled"
	default:
		return "failed"
	}
}

func runningLabelFor(state string) string {
	switch state {
	case actionStatusPendingConfirmation:
		return "等待确认"
	case actionStatusPaused:
		return "已暂停"
	case actionStatusExecuting, actionStatusCancelling, actionStatusCompensating:
		return "执行中"
	case actionStatusSucceeded, actionStatusCompensated:
		return "已完成"
	case actionStatusCancelled:
		return "已取消"
	case actionStatusExpired:
		return "已过期"
	default:
		return "失败"
	}
}

func checkpointForState(state string) string {
	switch state {
	case actionStatusPendingConfirmation:
		return "preview"
	case actionStatusPaused:
		return "paused"
	case actionStatusExecuting:
		return "execution"
	case actionStatusSucceeded:
		return "done"
	case actionStatusCancelled:
		return "cancelled"
	case actionStatusExpired:
		return "expired"
	default:
		return state
	}
}

// taskSnapshot is the user-visible status-bar projection of one action.
// Internal binding fields never enter this record.
type taskSnapshot struct {
	TaskID             string     `json:"task_id"`
	ActionID           string     `json:"action_id,omitempty"`
	Subagent           string     `json:"subagent"`
	Tool               string     `json:"tool"`
	DisplayName        string     `json:"display_name"`
	RunningLabel       string     `json:"running_label"`
	State              string     `json:"state"`
	VisibleState       string     `json:"visible_state"`
	Preview            string     `json:"preview,omitempty"`
	Checkpoint         string     `json:"checkpoint,omitempty"`
	CompensationStatus string     `json:"compensation_status,omitempty"`
	Attempts           int        `json:"attempts,omitempty"`
	CancelPolicy       string     `json:"cancel_policy,omitempty"`
	ConfirmationLevel  int        `json:"confirmation_level,omitempty"`
	Irreversible       bool       `json:"irreversible,omitempty"`
	Retryable          bool       `json:"retryable,omitempty"`
	Result             string     `json:"result,omitempty"`
	Error              string     `json:"error,omitempty"`
	ExpiresAt          *time.Time `json:"expires_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type taskEmitter func(taskSnapshot) error

type taskEmitterKey struct{}

func withTaskEmitter(ctx context.Context, emit taskEmitter) context.Context {
	return context.WithValue(ctx, taskEmitterKey{}, emit)
}

func taskEmitterFrom(ctx context.Context) taskEmitter {
	emit, _ := ctx.Value(taskEmitterKey{}).(taskEmitter)
	return emit
}

func taskEventPayload(sessionID string, task taskSnapshot) map[string]any {
	raw, _ := json.Marshal(task)
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		payload = map[string]any{}
	}
	payload["session_id"] = sessionID
	return payload
}

func emitTaskEvent(ctx context.Context, sessionID string, task taskSnapshot) {
	emit := taskEmitterFrom(ctx)
	if emit == nil {
		return
	}
	_ = emit(task)
}

func newActionID() string     { return "act_" + randHex(8) }
func newPendingID() string    { return "pnd_" + randHex(8) }
func newActionTaskID() string { return "task_" + randHex(8) }

func ensureActionMetadata(p *pendingAction) {
	if p == nil {
		return
	}
	policy := actionPolicyFor(p.Tool)
	if p.ActionID == "" {
		p.ActionID = newActionID()
	}
	if p.PendingID == "" {
		p.PendingID = newPendingID()
	}
	if p.TaskID == "" {
		p.TaskID = newActionTaskID()
	}
	if p.Status == "" {
		p.Status = actionStatusPendingConfirmation
	}
	if p.Subagent == "" {
		p.Subagent = policy.Subagent
	}
	if p.CancelPolicy == "" {
		p.CancelPolicy = policy.CancelPolicy
	}
	if p.ConfirmationLevel == 0 {
		p.ConfirmationLevel = policy.ConfirmationLevel
	}
	if policy.Irreversible {
		p.Irreversible = true
	}
	if p.Args == nil {
		p.Args = map[string]any{}
	}
	if p.CreatedAt == nil {
		now := time.Now()
		p.CreatedAt = &now
	}
	if p.UpdatedAt == nil {
		updated := *p.CreatedAt
		p.UpdatedAt = &updated
	}
}

func requiresSecondaryConfirmation(p *pendingAction) bool {
	if p == nil {
		return false
	}
	policy := actionPolicyFor(p.Tool)
	return p.Irreversible || policy.Irreversible || p.ConfirmationLevel >= 2 || policy.ConfirmationLevel >= 2
}

func secondaryConfirmationLevel(p *pendingAction) int {
	if p == nil {
		return 1
	}
	level := p.ConfirmationLevel
	if policy := actionPolicyFor(p.Tool); policy.ConfirmationLevel > level {
		level = policy.ConfirmationLevel
	}
	if level <= 0 {
		level = 1
	}
	return level
}

func (s *session) pendingList() []*pendingAction {
	if s == nil {
		return nil
	}
	if len(s.PendingActions) > 0 {
		return s.PendingActions
	}
	if s.PendingAction != nil {
		return []*pendingAction{s.PendingAction}
	}
	return nil
}

func (s *session) setPendingList(list []*pendingAction) {
	if s == nil {
		return
	}
	for _, p := range list {
		ensureActionMetadata(p)
	}
	if len(list) == 0 {
		s.PendingActions = nil
		s.PendingAction = nil
		return
	}
	s.PendingActions = append([]*pendingAction(nil), list...)
	s.PendingAction = list[0]
}

func (s *session) normalizePending() {
	if s == nil {
		return
	}
	if len(s.PendingActions) > 0 && s.PendingAction != nil {
		// Reconcile the legacy mirror persisted in older session payloads;
		// callers may edit pending_action.expires_at in place.
		for _, p := range s.PendingActions {
			if p.ActionID != "" && p.ActionID == s.PendingAction.ActionID {
				if s.PendingAction.ExpiresAt != nil {
					p.ExpiresAt = s.PendingAction.ExpiresAt
				}
				break
			}
		}
	}
	if len(s.PendingActions) == 0 && s.PendingAction != nil {
		s.PendingActions = []*pendingAction{s.PendingAction}
	}
	s.setPendingList(s.PendingActions)
}

func (s *session) addPending(p *pendingAction) {
	if s == nil || p == nil {
		return
	}
	ensureActionMetadata(p)
	list := append(append([]*pendingAction(nil), s.pendingList()...), p)
	s.setPendingList(list)
}

func (s *session) removePendingPtr(target *pendingAction) *pendingAction {
	if s == nil || target == nil {
		return nil
	}
	list := s.pendingList()
	kept := make([]*pendingAction, 0, len(list))
	var removed *pendingAction
	for _, p := range list {
		if p == target || (target.ActionID != "" && p.ActionID == target.ActionID) {
			if removed == nil {
				removed = p
			}
			continue
		}
		kept = append(kept, p)
	}
	s.setPendingList(kept)
	return removed
}

func (s *session) findPending(id string) *pendingAction {
	if s == nil || id == "" {
		return nil
	}
	for _, p := range s.pendingList() {
		ensureActionMetadata(p)
		if p.ActionID == id || p.PendingID == id || p.TaskID == id {
			return p
		}
	}
	return nil
}

func pendingCardView(p *pendingAction) map[string]any {
	if p == nil {
		return nil
	}
	ensureActionMetadata(p)
	policy := actionPolicyFor(p.Tool)
	level := p.ConfirmationLevel
	if policy.ConfirmationLevel > level {
		level = policy.ConfirmationLevel
	}
	cancelPolicy := p.CancelPolicy
	if cancelPolicy == "" {
		cancelPolicy = policy.CancelPolicy
	}
	displayName := policy.DisplayName
	view := map[string]any{
		"pending_id":         p.PendingID,
		"action_id":          p.ActionID,
		"task_id":            p.TaskID,
		"subagent":           p.Subagent,
		"tool":               p.Tool,
		"args":               p.Args,
		"preview":            p.Preview,
		"status":             p.Status,
		"cancel_policy":      cancelPolicy,
		"confirmation_level": level,
		"irreversible":       requiresSecondaryConfirmation(p),
		"display_name":       displayName,
		"running_label":      runningLabelFor(p.Status),
	}
	if view["args"] == nil {
		view["args"] = map[string]any{}
	}
	if p.ExpiresAt != nil {
		view["expires_at"] = p.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return view
}

func pendingActionsView(list []*pendingAction) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, p := range list {
		if p == nil {
			continue
		}
		out = append(out, pendingCardView(p))
	}
	return out
}

func taskSnapshotsView(tasks []taskSnapshot) []taskSnapshot {
	if len(tasks) == 0 {
		return []taskSnapshot{}
	}
	return append([]taskSnapshot(nil), tasks...)
}

func activePendingView(ses *session) *pendingAction {
	if ses == nil {
		return nil
	}
	list := ses.pendingList()
	if len(list) == 0 {
		return nil
	}
	return list[0]
}

func actorFromContext(ctx context.Context) string {
	identity, ok := requestIdentityFrom(ctx)
	if !ok {
		return ""
	}
	return identity.ActorSubjectID
}

func clipText(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return string(r[:maxRunes]) + "…"
}

func (h *Handler) updateActionTask(ctx context.Context, sessionID string, tenantID uint64, ses *session, pa *pendingAction, state, result, errMsg string, retryable bool) *taskSnapshot {
	if ses == nil || pa == nil {
		return nil
	}
	ensureActionMetadata(pa)
	now := time.Now()
	policy := actionPolicyFor(pa.Tool)
	level := secondaryConfirmationLevel(pa)
	if !requiresSecondaryConfirmation(pa) {
		level = 1
	}
	var snap *taskSnapshot
	for i := range ses.Tasks {
		if ses.Tasks[i].TaskID == pa.TaskID {
			snap = &ses.Tasks[i]
			break
		}
	}
	if snap == nil {
		snap = &taskSnapshot{TaskID: pa.TaskID, CreatedAt: now}
		ses.Tasks = append(ses.Tasks, *snap)
		snap = &ses.Tasks[len(ses.Tasks)-1]
	}
	snap.ActionID = pa.ActionID
	snap.Subagent = pa.Subagent
	if snap.Subagent == "" {
		snap.Subagent = policy.Subagent
	}
	snap.Tool = pa.Tool
	snap.DisplayName = policy.DisplayName
	snap.State = state
	snap.VisibleState = visibleStateFor(state)
	snap.RunningLabel = runningLabelFor(state)
	snap.Preview = pa.Preview
	snap.Checkpoint = checkpointForState(state)
	if snap.CompensationStatus == "" {
		if pa.CompensationStatus != "" {
			snap.CompensationStatus = pa.CompensationStatus
		} else {
			snap.CompensationStatus = "not_applicable"
		}
	} else if pa.CompensationStatus != "" {
		snap.CompensationStatus = pa.CompensationStatus
	}
	if state == actionStatusExecuting {
		snap.Attempts++
	}
	snap.CancelPolicy = pa.CancelPolicy
	snap.ConfirmationLevel = level
	snap.Irreversible = requiresSecondaryConfirmation(pa)
	snap.Retryable = retryable
	snap.ExpiresAt = pa.ExpiresAt
	if result != "" {
		snap.Result = clipText(sanitizeReply(result), 500)
	}
	if errMsg != "" {
		snap.Error = clipText(errMsg, 500)
	} else {
		snap.Error = ""
	}
	snap.UpdatedAt = now
	if len(ses.Tasks) > 20 {
		ses.Tasks = ses.Tasks[len(ses.Tasks)-20:]
	}
	copied := *snap
	h.persistActionTask(ctx, sessionID, tenantID, copied)
	emitTaskEvent(ctx, sessionID, copied)
	return &copied
}

func (h *Handler) findTaskSnapshot(ses *session, taskID string) *taskSnapshot {
	if ses == nil || taskID == "" {
		return nil
	}
	for i := range ses.Tasks {
		if ses.Tasks[i].TaskID == taskID {
			copied := ses.Tasks[i]
			return &copied
		}
	}
	return nil
}

func (h *Handler) persistActionTask(ctx context.Context, sessionID string, tenantID uint64, task taskSnapshot) {
	if h.st == nil {
		return
	}
	artifacts, _ := json.Marshal(map[string]any{
		"action_id":           task.ActionID,
		"tool":                task.Tool,
		"preview":             task.Preview,
		"checkpoint":          task.Checkpoint,
		"compensation_status": task.CompensationStatus,
		"attempts":            task.Attempts,
	})
	errorJSON := ""
	statusMessage := task.Result
	if task.Error != "" {
		statusMessage = task.Error
		raw, _ := json.Marshal(map[string]any{"message": task.Error})
		errorJSON = string(raw)
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := h.st.SaveAgentTask(saveCtx, store.AgentTaskRecord{
		TaskID:         task.TaskID,
		ContextID:      sessionID,
		SessionID:      sessionID,
		WorkspaceID:    tenantID,
		ActorSubjectID: actorFromContext(ctx),
		Source:         "main_agent",
		AgentID:        task.Subagent,
		Skill:          task.Tool,
		State:          task.State,
		StatusMessage:  statusMessage,
		ArtifactsJSON:  string(artifacts),
		ErrorJSON:      errorJSON,
		CreatedAt:      task.CreatedAt,
		UpdatedAt:      task.UpdatedAt,
	})
	if err != nil && h.log != nil {
		h.log.Error("persist action task", "task", task.TaskID, "err", err)
	}
}

func (h *Handler) recordActionEvent(ctx context.Context, sessionID string, tenantID uint64, pa *pendingAction, eventType, state string, detail map[string]any) {
	if h.st == nil || pa == nil {
		return
	}
	ensureActionMetadata(pa)
	if detail == nil {
		detail = map[string]any{}
	}
	if _, ok := detail["tool"]; !ok {
		detail["tool"] = pa.Tool
	}
	if _, ok := detail["action_id"]; !ok {
		detail["action_id"] = pa.ActionID
	}
	if _, ok := detail["status"]; !ok {
		detail["status"] = pa.Status
	}
	raw, _ := json.Marshal(detail)
	workspaceID := tenantID
	actor := ""
	if identity, ok := requestIdentityFrom(ctx); ok {
		actor = identity.ActorSubjectID
		if identity.TenantID > 0 {
			workspaceID = identity.TenantID
		}
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := h.st.AppendAgentActionEvent(saveCtx, store.AgentActionEventRecord{
		EventType:      eventType,
		SessionID:      sessionID,
		TaskID:         pa.TaskID,
		ActionID:       pa.ActionID,
		AgentID:        pa.Subagent,
		Skill:          pa.Tool,
		ActorSubjectID: actor,
		WorkspaceID:    workspaceID,
		State:          state,
		DetailJSON:     string(raw),
		CreatedAt:      time.Now(),
	})
	if err != nil && h.log != nil {
		h.log.Error("record action event", "event", eventType, "action", pa.ActionID, "err", err)
	}
}

func (h *Handler) saveSessionIfPossible(ctx context.Context, sessionID string, ses *session) {
	if h.rdb == nil || ses == nil {
		return
	}
	if err := h.saveSession(ctx, sessionID, ses); err != nil && h.log != nil {
		h.log.Error("save session", "sid", sessionID, "err", err)
	}
}

func (h *Handler) ensurePendingTaskSnapshots(ctx context.Context, sessionID string, tenantID uint64, ses *session) bool {
	if ses == nil {
		return false
	}
	changed := false
	for _, pa := range ses.pendingList() {
		before := pa.ActionID + pa.TaskID + pa.Status
		ensureActionMetadata(pa)
		if before != pa.ActionID+pa.TaskID+pa.Status {
			changed = true
		}
		if h.findTaskSnapshot(ses, pa.TaskID) != nil {
			continue
		}
		state := pa.Status
		if state == "" {
			state = actionStatusPendingConfirmation
		}
		h.updateActionTask(ctx, sessionID, tenantID, ses, pa, state, "", "", pa.Retryable)
		changed = true
	}
	return changed
}

func (h *Handler) recoverInterruptedActions(ctx context.Context, sessionID string, tenantID uint64, ses *session) bool {
	if ses == nil {
		return false
	}
	recovered := false
	for _, pa := range ses.pendingList() {
		ensureActionMetadata(pa)
		if pa.Status == actionStatusExecuting || pa.Status == actionStatusCancelling || pa.Status == actionStatusCompensating {
			pa.Status = actionStatusFailed
			pa.Retryable = true
			h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusFailed, "", "上次执行中断，请确认后重试", true)
			h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.recovered", actionStatusFailed, map[string]any{"reason": "interrupted"})
			recovered = true
		}
	}
	return recovered
}

func (h *Handler) expirePendingActions(ctx context.Context, sessionID string, tenantID uint64, ses *session, userMsg string, now time.Time) ([]*pendingAction, string) {
	if ses == nil {
		return nil, ""
	}
	list := ses.pendingList()
	var expired []*pendingAction
	kept := make([]*pendingAction, 0, len(list))
	for _, pa := range list {
		ensureActionMetadata(pa)
		if pa.ExpiresAt != nil && now.After(*pa.ExpiresAt) {
			pa.Status = actionStatusExpired
			expired = append(expired, pa)
			continue
		}
		kept = append(kept, pa)
	}
	if len(expired) == 0 {
		return nil, ""
	}
	ses.setPendingList(kept)
	for _, pa := range expired {
		h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusExpired, "", "预览已过期", false)
		h.audit(ctx, sessionID, tenantID, "expire_confirmation", pa.Args, false, pa.Preview, "expired", "expired")
		h.recordActionEvent(ctx, sessionID, tenantID, pa, "card.expired", actionStatusExpired, nil)
	}
	stopReply := ""
	if classifyConfirmation(userMsg) == 1 || classifyConfirmation(userMsg) == -1 {
		stopReply = "这次预览已过期，没有做任何改动。如需办理，请重新提交申请以生成新的预览。"
		ses.History = append(ses.History, Message{Role: "assistant", Content: stopReply})
	}
	return expired, stopReply
}

// expirePending is kept for callers that only inspect the in-memory session
// without a Handler (no audit/task persistence).
func expirePending(ses *session, userMsg string, now time.Time) (*pendingAction, string) {
	if ses == nil {
		return nil, ""
	}
	list := ses.pendingList()
	var expired []*pendingAction
	kept := make([]*pendingAction, 0, len(list))
	for _, pa := range list {
		ensureActionMetadata(pa)
		if pa.ExpiresAt != nil && now.After(*pa.ExpiresAt) {
			pa.Status = actionStatusExpired
			expired = append(expired, pa)
			continue
		}
		kept = append(kept, pa)
	}
	if len(expired) == 0 {
		return nil, ""
	}
	ses.setPendingList(kept)
	if classifyConfirmation(userMsg) == 1 || classifyConfirmation(userMsg) == -1 {
		reply := "这次预览已过期，没有做任何改动。如需办理，请重新提交申请以生成新的预览。"
		ses.History = append(ses.History, Message{Role: "assistant", Content: reply})
		return expired[0], reply
	}
	return expired[0], ""
}

func (h *Handler) newPendingAction(name string, args map[string]any, preview string, tenantID uint64, commerceToken string, expiresAt *time.Time) *pendingAction {
	if args == nil {
		args = map[string]any{}
	}
	pa := &pendingAction{
		Tool:          name,
		Args:          args,
		Preview:       preview,
		IdemKey:       newIdemKey(name),
		TenantID:      tenantID,
		CommerceToken: commerceToken,
		ExpiresAt:     expiresAt,
	}
	ensureActionMetadata(pa)
	return pa
}

func (h *Handler) billingActionAllowed(ctx context.Context, pa *pendingAction) bool {
	if pa == nil || !isBillingWriteTool(pa.Tool) {
		return true
	}
	if pa.RemoteAgent != "" {
		return h.billingRemoteToolAllowed(ctx, pa.Tool)
	}
	return h.billingToolAllowed(ctx, pa.Tool)
}

func (h *Handler) executePendingAction(ctx context.Context, sessionID string, tenantID uint64, ses *session, pa *pendingAction, decision string, acknowledged bool, confirmationLevel int) (string, traceItem) {
	started := time.Now()
	ensureActionMetadata(pa)
	if tenantID == 0 {
		tenantID = pa.TenantID
	}
	if !h.billingActionAllowed(ctx, pa) {
		reply := "错误：当前对话中没有启用该工具"
		h.audit(ctx, sessionID, tenantID, pa.Tool, pa.Args, true, pa.Preview, reply, "failure")
		trace := traceItem{
			Tool: pa.Tool, Args: jsonString(pa.Args), ResolvedArgs: jsonString(pa.Args),
			Confirmed: true, Preview: pa.Preview, Result: reply, Phase: "execute", Outcome: "failure",
			DurationMS: float64(time.Since(started)) / float64(time.Millisecond),
		}
		return reply, trace
	}
	pa.Status = actionStatusExecuting
	pa.UpdatedAt = actionNowPtr()
	pa.Retryable = false
	h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusExecuting, "", "", false)
	h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.executing", actionStatusExecuting, map[string]any{
		"confirmation_level": secondaryConfirmationLevel(pa),
		"attempts":           h.taskAttempts(ses, pa.TaskID),
	})
	h.saveSessionIfPossible(ctx, sessionID, ses)

	if pa.RemoteAgent != "" {
		return h.executeRemotePendingAction(ctx, sessionID, tenantID, ses, pa, decision, acknowledged, confirmationLevel, started)
	}

	var result string
	var err error
	if isCommerceWriteTool(pa.Tool) {
		runtime := commerceRuntimeFrom(ctx)
		if runtime == nil {
			err = errCommerceUnavailable
		} else {
			result, err = confirmCommerceWrite(ctx, runtime, pa)
		}
	} else {
		result, err = h.runTimedTool(ctx, pa.Tool, pa.Args, pa.TenantID, pa.IdemKey)
	}

	outcome := "success"
	reply := result
	if err != nil {
		outcome = "failure"
		if isCommerceWriteTool(pa.Tool) {
			if h.log != nil {
				h.log.Error("commerce confirmation failed", "tool", pa.Tool, "err", err)
			}
			switch {
			case errors.Is(err, ErrCompensationFailed):
				pa.Status = actionStatusFailed
				pa.Retryable = false
				pa.CompensationStatus = CompensationFailedStatus
				reply = commerceErrorReply(err)
				ses.removePendingPtr(pa)
			case errors.Is(err, ErrBatchCompensated):
				pa.Status = actionStatusFailed
				pa.Retryable = false
				pa.CompensationStatus = CompensationCompensated
				reply = commerceErrorReply(err)
				ses.removePendingPtr(pa)
			case errors.Is(err, ErrConfirmationTokenExpired) || errors.Is(err, ErrConfirmationTokenUsed) ||
				errors.Is(err, ErrConfirmationTokenMismatch) || errors.Is(err, ErrCartVersionChanged) ||
				errors.Is(err, ErrConfirmationConsumed):
				reply = commerceErrorReply(err)
				ses.removePendingPtr(pa)
				pa.Status = actionStatusFailed
				pa.Retryable = false
			default:
				pa.Status = actionStatusFailed
				pa.Retryable = true
				reply = "执行失败：" + commerceErrorReply(err)
			}
		} else {
			pa.Status = actionStatusFailed
			pa.Retryable = true
			reply = "执行失败：" + err.Error() + "账户已恢复到未处理状态。"
		}
		h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusFailed, "", reply, pa.Retryable)
		h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.failed", actionStatusFailed, map[string]any{
			"retryable": pa.Retryable,
		})
	} else {
		ses.removePendingPtr(pa)
		pa.Status = actionStatusSucceeded
		pa.Retryable = false
		reply = sanitizeReply(reply)
		h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusSucceeded, reply, "", false)
		h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.succeeded", actionStatusSucceeded, nil)
	}
	reply = sanitizeReply(reply)
	h.audit(ctx, sessionID, tenantID, pa.Tool, pa.Args, true, pa.Preview, reply, outcome)
	trace := traceItem{
		Tool: pa.Tool, Args: jsonString(pa.Args), ResolvedArgs: jsonString(pa.Args),
		Confirmed: true, Preview: pa.Preview, Result: reply, Phase: "execute", Outcome: outcome,
		DurationMS: float64(time.Since(started)) / float64(time.Millisecond),
	}
	h.saveSessionIfPossible(ctx, sessionID, ses)
	return reply, trace
}

func (h *Handler) executeRemotePendingAction(ctx context.Context, sessionID string, tenantID uint64, ses *session, pa *pendingAction, decision string, acknowledged bool, confirmationLevel int, started time.Time) (string, traceItem) {
	if decision == "" {
		decision = "confirm"
	}
	result, err := h.decideSubagentAction(ctx, sessionID, tenantID, pa.RemoteAgent, pa.ActionID, decision, acknowledged, confirmationLevel)
	outcome := "success"
	reply := ""
	if err != nil {
		outcome = "failure"
		reply = "执行失败：" + remoteServiceLabel(pa.RemoteAgent) + "暂不可用，请稍后重试。"
		if h.log != nil {
			h.log.Error("remote action decision failed", "tool", pa.Tool, "action", pa.ActionID, "err", err)
		}
		pa.Status = actionStatusFailed
		pa.Retryable = true
		h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusFailed, "", reply, true)
		h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.failed", actionStatusFailed, map[string]any{"retryable": true, "reason": "subagent_unavailable"})
	} else if result == nil {
		outcome = "failure"
		reply = "执行失败：" + remoteServiceLabel(pa.RemoteAgent) + "暂不可用，请稍后重试。"
		pa.Status = actionStatusFailed
		pa.Retryable = true
		h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusFailed, "", reply, true)
		h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.failed", actionStatusFailed, map[string]any{"retryable": true, "reason": "empty_result"})
	} else {
		switch result.State {
		case actionStatusSucceeded:
			reply = strings.TrimSpace(result.StatusMessage)
			if reply == "" {
				reply = "操作已完成。"
			}
			ses.removePendingPtr(pa)
			pa.Status = actionStatusSucceeded
			pa.Retryable = false
			reply = sanitizeReply(reply)
			h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusSucceeded, reply, "", false)
			h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.succeeded", actionStatusSucceeded, nil)
		case actionStatusFailed:
			outcome = "failure"
			reply = strings.TrimSpace(result.StatusMessage)
			if reply == "" {
				reply = "执行失败，请稍后重试。"
			}
			pa.Status = actionStatusFailed
			pa.Retryable = result.Retryable
			if result.CompensationStatus != "" {
				pa.CompensationStatus = result.CompensationStatus
			}
			if !result.Retryable {
				ses.removePendingPtr(pa)
			}
			h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusFailed, "", reply, pa.Retryable)
			h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.failed", actionStatusFailed, map[string]any{"retryable": pa.Retryable})
		case actionStatusExpired:
			outcome = "expired"
			reply = strings.TrimSpace(result.StatusMessage)
			if reply == "" {
				reply = "该预览已过期，请重新提交申请"
			}
			ses.removePendingPtr(pa)
			pa.Status = actionStatusExpired
			pa.Retryable = false
			h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusExpired, "", reply, false)
			h.recordActionEvent(ctx, sessionID, tenantID, pa, "card.expired", actionStatusExpired, nil)
		default:
			outcome = "failure"
			reply = strings.TrimSpace(result.StatusMessage)
			if reply == "" {
				reply = "执行失败，请稍后重试。"
			}
			if result.ErrorCode == a2a.ActionErrorNotFound {
				ses.removePendingPtr(pa)
			}
			pa.Status = actionStatusFailed
			pa.Retryable = false
			h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusFailed, "", reply, false)
			h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.failed", actionStatusFailed, map[string]any{"retryable": false, "error_code": result.ErrorCode})
		}
	}
	reply = sanitizeReply(reply)
	h.audit(ctx, sessionID, tenantID, pa.Tool, pa.Args, true, pa.Preview, reply, outcome)
	trace := traceItem{
		Tool: pa.Tool, Args: jsonString(pa.Args), ResolvedArgs: jsonString(pa.Args),
		Confirmed: true, Preview: pa.Preview, Result: reply, Phase: "execute", Outcome: outcome,
		DurationMS: float64(time.Since(started)) / float64(time.Millisecond),
	}
	h.saveSessionIfPossible(ctx, sessionID, ses)
	return reply, trace
}

func remoteServiceLabel(agentID string) string {
	switch agentID {
	case "billing":
		return "计费服务"
	case "commerce":
		return "商城服务"
	default:
		return "子 Agent 服务"
	}
}

func (h *Handler) writeRemoteDecisionFailure(ctx context.Context, w http.ResponseWriter, sessionID string, tenantID uint64, pa *pendingAction, result *a2a.ActionDecisionResult, decision string) bool {
	if result == nil {
		writeJSONForRequest(ctx, w, http.StatusServiceUnavailable, map[string]any{"error": remoteServiceLabel(pa.RemoteAgent) + "暂不可用，请稍后重试"})
		return true
	}
	if result.ErrorCode == a2a.ActionErrorNotFound {
		writeJSONForRequest(ctx, w, http.StatusNotFound, map[string]any{"error": "没有找到对应的待确认操作"})
		return true
	}
	if result.ErrorCode == a2a.ActionErrorExpired || result.State == actionStatusExpired {
		writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": "该预览已过期，请重新提交申请"})
		return true
	}
	if result.ErrorCode == a2a.ActionErrorConfirmationRequired {
		writeJSONForRequest(ctx, w, http.StatusBadRequest, map[string]any{"error": "该操作不可逆，请完成二次确认后再提交"})
		return true
	}
	if result.ErrorCode == a2a.ActionErrorBuyerRequired {
		writeJSONForRequest(ctx, w, http.StatusBadRequest, map[string]any{"error": "这项操作需要你以商城买家的身份登录后再试；当前会话没有可验证的买家身份。"})
		return true
	}
	if result.ErrorCode == a2a.ActionErrorCancelRejected {
		if decision == "cancel" {
			h.recordActionEvent(ctx, sessionID, tenantID, pa, "action.cancel_rejected", pa.Status, nil)
		}
		message := strings.TrimSpace(result.StatusMessage)
		if message == "" {
			message = "操作正在执行，暂时不能取消"
		}
		writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": message})
		return true
	}
	message := strings.TrimSpace(result.StatusMessage)
	if message == "" {
		message = "当前状态不能执行该操作"
	}
	writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": message})
	return true
}

func (h *Handler) taskAttempts(ses *session, taskID string) int {
	if snap := h.findTaskSnapshot(ses, taskID); snap != nil {
		return snap.Attempts
	}
	return 1
}

func (h *Handler) attachCommerceRuntime(ctx context.Context, r *http.Request, identity requestIdentity) context.Context {
	if h.commerceBaseURL == "" {
		return ctx
	}
	buyerToken, hasBuyer := BuyerTokenFromRequest(r)
	if identity.JWT {
		if identity.WorkspaceAccess == nil && identity.BearerToken != "" {
			buyerToken, hasBuyer = identity.BearerToken, true
		} else {
			buyerToken, hasBuyer = "", false
		}
	}
	if identity.Local {
		buyerToken, hasBuyer = authcontext.LocalSubjectID, true
	}
	if !hasBuyer {
		return ctx
	}
	secret := h.commerceConfirmationSecret
	if len(secret) == 0 {
		secret = commerceTokenSecret
	}
	var usage TokenUsage = commerceTokenUsage
	if h.rdb != nil {
		usage = NewRedisTokenUsage(h.rdb)
	}
	runtime, err := NewCommerceRuntimeWithConfirmation(h.commerceBaseURL, buyerToken, secret, usage)
	if err != nil {
		if h.log != nil {
			h.log.Error("commerce runtime", "err", err)
		}
		return ctx
	}
	return WithCommerceRuntime(ctx, runtime)
}

var errSessionBusy = errors.New("agent: session busy")

const releaseSessionLockScript = `if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) else return 0 end`

func sessionLockKey(id string) string { return "agent:session:lock:" + id }

// lockSession serializes session read-modify-save across replicas for one
// session id. It waits for the current turn to release, then fails with
// errSessionBusy so concurrent card clicks cannot execute twice or overwrite
// each other's pending list.
func (h *Handler) lockSession(ctx context.Context, sid string) (func(), error) {
	if h.rdb == nil {
		return func() {}, nil
	}
	key := sessionLockKey(sid)
	token := randHex(8)
	waitUntil := time.Now().Add(30 * time.Second)
	for {
		ok, err := h.rdb.SetNX(ctx, key, token, 15*time.Minute).Result()
		if err != nil {
			return nil, err
		}
		if ok {
			return func() {
				releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = h.rdb.Eval(releaseCtx, releaseSessionLockScript, []string{key}, token).Err()
			}, nil
		}
		if !time.Now().Before(waitUntil) {
			return nil, errSessionBusy
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func sessionLockErrorStatus(err error) (int, string) {
	if errors.Is(err, errSessionBusy) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return http.StatusConflict, "会话正在处理中，请稍后重试"
	}
	return http.StatusServiceUnavailable, "会话服务暂不可用"
}

func actionDecisionUserMessage(decision string) string {
	switch decision {
	case "confirm":
		return "确认执行该操作。"
	case "cancel":
		return "取消该操作。"
	case "pause":
		return "暂停该操作。"
	case "resume":
		return "恢复该操作。"
	case "terminate":
		return "管理员终止该操作。"
	case "retry":
		return "管理员重试该操作。"
	case "compensate":
		return "管理员补偿该操作。"
	default:
		return decision
	}
}

// handleAction handles POST /actions: a structured card decision bound to a
// single action_id. Natural-language confirmation keeps its compatibility path
// in /chat only and cannot authorize irreversible actions.
func (h *Handler) handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		SessionID                string `json:"session_id"`
		ActionID                 string `json:"action_id"`
		Decision                 string `json:"decision"`
		AcknowledgedIrreversible bool   `json:"acknowledged_irreversible"`
		ConfirmationLevel        int    `json:"confirmation_level"`
		TenantID                 uint64 `json:"tenant_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad json body"})
		return
	}
	identity, ok := h.resolveIdentity(w, r, req.TenantID)
	if !ok {
		return
	}
	ctx := withRequestIdentity(r.Context(), identity)
	ctx = h.attachCommerceRuntime(ctx, r, identity)
	isAdmin := identity.Source == "agent_admin"
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.ActionID = strings.TrimSpace(req.ActionID)
	req.Decision = strings.ToLower(strings.TrimSpace(req.Decision))
	requestedDecision := req.Decision
	adminAction := ""
	if isAdmin {
		switch req.Decision {
		case "terminate":
			adminAction = "terminate"
			req.Decision = "cancel"
		case "retry":
			adminAction = "retry"
			req.Decision = "resume"
		case "compensate":
			adminAction = "compensate"
		}
	}
	if req.SessionID == "" || utf8.RuneCountInString(req.SessionID) > 64 {
		writeJSONForRequest(ctx, w, http.StatusBadRequest, map[string]any{"error": "session_id 无效"})
		return
	}
	if req.ActionID == "" || utf8.RuneCountInString(req.ActionID) > 64 {
		writeJSONForRequest(ctx, w, http.StatusBadRequest, map[string]any{"error": "action_id 不能为空"})
		return
	}
	if adminAction == "compensate" {
		// Validated after the action lookup so non-admin callers keep the
		// standard card decision contract.
	} else {
		switch req.Decision {
		case "confirm", "cancel", "pause", "resume":
		default:
			writeJSONForRequest(ctx, w, http.StatusBadRequest, map[string]any{"error": "decision 必须是 confirm、cancel、pause 或 resume"})
			return
		}
	}
	tenantID := identity.TenantID
	if h.st != nil {
		if err := h.st.RecordSession(ctx, req.SessionID, tenantID, identity.APIKeyID, identity.ActorSubjectID); err != nil {
			if errors.Is(err, store.ErrSessionTenantMismatch) {
				writeJSONForRequest(ctx, w, http.StatusForbidden, map[string]any{"error": "无权访问该客服会话"})
			} else {
				writeJSONForRequest(ctx, w, http.StatusServiceUnavailable, map[string]any{"error": "会话服务暂不可用"})
			}
			return
		}
	}
	unlock, lockErr := h.lockSession(ctx, req.SessionID)
	if lockErr != nil {
		status, message := sessionLockErrorStatus(lockErr)
		writeJSONForRequest(ctx, w, status, map[string]any{"error": message})
		return
	}
	defer unlock()
	if h.rdb == nil {
		writeJSONForRequest(ctx, w, http.StatusServiceUnavailable, map[string]any{"error": "会话服务暂不可用"})
		return
	}
	ses, err := h.loadSession(ctx, req.SessionID)
	if err != nil {
		writeJSONForRequest(ctx, w, http.StatusInternalServerError, map[string]any{"error": "session 读取失败"})
		return
	}
	ses.normalizePending()
	recovered := h.recoverInterruptedActions(ctx, req.SessionID, tenantID, ses)
	ensured := h.ensurePendingTaskSnapshots(ctx, req.SessionID, tenantID, ses)
	expired, _ := h.expirePendingActions(ctx, req.SessionID, tenantID, ses, "", time.Now())
	if recovered || ensured || len(expired) > 0 {
		if saveErr := h.saveSession(ctx, req.SessionID, ses); saveErr != nil {
			if h.log != nil {
				h.log.Error("save session", "sid", req.SessionID, "err", saveErr)
			}
			writeJSONForRequest(ctx, w, http.StatusServiceUnavailable, map[string]any{"error": "会话状态保存失败"})
			return
		}
	}
	if len(expired) > 0 {
		for _, item := range expired {
			if item.ActionID == req.ActionID || item.PendingID == req.ActionID {
				writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": "该预览已过期，请重新提交申请"})
				return
			}
		}
	}
	pa := ses.findPending(req.ActionID)
	if pa == nil {
		writeJSONForRequest(ctx, w, http.StatusNotFound, map[string]any{"error": "没有找到对应的待确认操作"})
		return
	}
	if pa.TenantID != 0 && pa.TenantID != tenantID {
		writeJSONForRequest(ctx, w, http.StatusForbidden, map[string]any{"error": "无权操作该待确认事项"})
		return
	}
	if pa.ExpiresAt != nil && time.Now().After(*pa.ExpiresAt) {
		writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": "该预览已过期，请重新提交申请"})
		return
	}
	if adminAction == "compensate" {
		h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "action.admin_compensate_rejected", pa.Status, map[string]any{
			"reason": "not_applicable",
		})
		writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": "当前动作没有可执行的补偿步骤"})
		return
	}
	if adminAction == "retry" && !(pa.Status == actionStatusFailed && pa.Retryable) {
		writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": "当前状态不能重试该操作"})
		return
	}

	fields := map[string]any{
		"session_id": req.SessionID,
		"action_id":  pa.ActionID,
		"decision":   req.Decision,
	}
	switch req.Decision {
	case "confirm":
		if !h.billingActionAllowed(ctx, pa) {
			writeJSONForRequest(ctx, w, http.StatusForbidden, map[string]any{"error": "当前对话中没有启用该工具"})
			return
		}
		if pa.Status == actionStatusPaused {
			writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": "操作已暂停，请先恢复后再确认"})
			return
		}
		if pa.Status != actionStatusPendingConfirmation && !(pa.Status == actionStatusFailed && pa.Retryable) {
			writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": "当前状态不能确认该操作"})
			return
		}
		if requiresSecondaryConfirmation(pa) {
			level := secondaryConfirmationLevel(pa)
			if !req.AcknowledgedIrreversible || req.ConfirmationLevel < level {
				h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "action.secondary_confirmation_rejected", pa.Status, map[string]any{
					"required_level": level,
				})
				writeJSONForRequest(ctx, w, http.StatusBadRequest, map[string]any{"error": "该操作不可逆，请完成二次确认后再提交"})
				return
			}
			h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "card.secondary_confirmed", pa.Status, map[string]any{
				"confirmation_level": req.ConfirmationLevel,
			})
		}
		h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "card.confirmed", pa.Status, map[string]any{
			"acknowledged_irreversible": req.AcknowledgedIrreversible,
			"confirmation_level":        req.ConfirmationLevel,
		})
		if pa.Status == actionStatusFailed {
			h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "action.retry_requested", pa.Status, nil)
		}
		reply, trace := h.executePendingAction(ctx, req.SessionID, tenantID, ses, pa, "confirm", req.AcknowledgedIrreversible, req.ConfirmationLevel)
		fields["reply"] = reply
		fields["trace"] = []traceItem{trace}
		if snap := h.findTaskSnapshot(ses, pa.TaskID); snap != nil {
			fields["task"] = snap
		}
	case "cancel":
		if pa.Status == actionStatusExecuting || pa.Status == actionStatusCancelling || pa.Status == actionStatusCompensating {
			h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "action.cancel_rejected", pa.Status, nil)
			writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": "操作正在执行，暂时不能取消"})
			return
		}
		cancelReply := "好的，已取消本次操作，没有做任何改动。"
		if pa.RemoteAgent != "" {
			result, err := h.decideSubagentAction(ctx, req.SessionID, tenantID, pa.RemoteAgent, pa.ActionID, "cancel", req.AcknowledgedIrreversible, req.ConfirmationLevel)
			if err != nil {
				result = nil
			}
			if result == nil || result.State != actionStatusCancelled || result.ErrorCode != "" {
				if h.writeRemoteDecisionFailure(ctx, w, req.SessionID, tenantID, pa, result, "cancel") {
					return
				}
			}
			if msg := strings.TrimSpace(result.StatusMessage); msg != "" {
				cancelReply = msg
			}
		}
		ses.removePendingPtr(pa)
		pa.Status = actionStatusCancelled
		pa.Retryable = false
		pa.UpdatedAt = actionNowPtr()
		h.updateActionTask(ctx, req.SessionID, tenantID, ses, pa, actionStatusCancelled, "", "", false)
		h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "card.cancelled", actionStatusCancelled, nil)
		if adminAction == "terminate" {
			h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "action.admin_terminated", actionStatusCancelled, nil)
		}
		h.audit(ctx, req.SessionID, tenantID, "cancel_confirmation", pa.Args, false, pa.Preview, "cancelled", "cancelled")
		fields["reply"] = cancelReply
		if snap := h.findTaskSnapshot(ses, pa.TaskID); snap != nil {
			fields["task"] = snap
		}
	case "pause":
		if pa.Status != actionStatusPendingConfirmation {
			writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": "当前状态不能暂停该操作"})
			return
		}
		pauseReply := "已暂停该操作，恢复前不会执行。"
		if pa.RemoteAgent != "" {
			result, err := h.decideSubagentAction(ctx, req.SessionID, tenantID, pa.RemoteAgent, pa.ActionID, "pause", req.AcknowledgedIrreversible, req.ConfirmationLevel)
			if err != nil {
				result = nil
			}
			if result == nil || result.State != actionStatusPaused || result.ErrorCode != "" {
				if h.writeRemoteDecisionFailure(ctx, w, req.SessionID, tenantID, pa, result, "pause") {
					return
				}
			}
			if msg := strings.TrimSpace(result.StatusMessage); msg != "" {
				pauseReply = msg
			}
		}
		pa.Status = actionStatusPaused
		pa.UpdatedAt = actionNowPtr()
		h.updateActionTask(ctx, req.SessionID, tenantID, ses, pa, actionStatusPaused, "", "", false)
		h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "card.paused", actionStatusPaused, nil)
		h.audit(ctx, req.SessionID, tenantID, "pause_action", pa.Args, false, pa.Preview, "paused", "paused")
		fields["reply"] = pauseReply
		if snap := h.findTaskSnapshot(ses, pa.TaskID); snap != nil {
			fields["task"] = snap
		}
	case "resume":
		switch {
		case pa.Status == actionStatusPaused:
			resumeReply := "已恢复该操作，请确认后执行。"
			if pa.RemoteAgent != "" {
				result, err := h.decideSubagentAction(ctx, req.SessionID, tenantID, pa.RemoteAgent, pa.ActionID, "resume", req.AcknowledgedIrreversible, req.ConfirmationLevel)
				if err != nil {
					result = nil
				}
				if result == nil || result.State != actionStatusPendingConfirmation || result.ErrorCode != "" {
					if h.writeRemoteDecisionFailure(ctx, w, req.SessionID, tenantID, pa, result, "resume") {
						return
					}
				}
				if msg := strings.TrimSpace(result.StatusMessage); msg != "" {
					resumeReply = msg
				}
			}
			pa.Status = actionStatusPendingConfirmation
			pa.UpdatedAt = actionNowPtr()
			h.updateActionTask(ctx, req.SessionID, tenantID, ses, pa, actionStatusPendingConfirmation, "", "", false)
			h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "card.resumed", actionStatusPendingConfirmation, nil)
			h.audit(ctx, req.SessionID, tenantID, "resume_action", pa.Args, false, pa.Preview, "pending_confirmation", "pending")
			fields["reply"] = resumeReply
		case pa.Status == actionStatusFailed && pa.Retryable:
			if !h.billingActionAllowed(ctx, pa) {
				writeJSONForRequest(ctx, w, http.StatusForbidden, map[string]any{"error": "当前对话中没有启用该工具"})
				return
			}
			if requiresSecondaryConfirmation(pa) {
				level := secondaryConfirmationLevel(pa)
				if !req.AcknowledgedIrreversible || req.ConfirmationLevel < level {
					h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "action.secondary_confirmation_rejected", pa.Status, map[string]any{
						"required_level": level,
					})
					writeJSONForRequest(ctx, w, http.StatusBadRequest, map[string]any{"error": "该操作不可逆，请完成二次确认后再提交"})
					return
				}
				h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "card.secondary_confirmed", pa.Status, map[string]any{
					"confirmation_level": req.ConfirmationLevel,
				})
			}
			h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "action.retry_requested", pa.Status, nil)
			if adminAction == "retry" {
				h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "action.admin_retried", pa.Status, nil)
			}
			h.recordActionEvent(ctx, req.SessionID, tenantID, pa, "card.resumed", pa.Status, nil)
			reply, trace := h.executePendingAction(ctx, req.SessionID, tenantID, ses, pa, "confirm", req.AcknowledgedIrreversible, req.ConfirmationLevel)
			fields["reply"] = reply
			fields["trace"] = []traceItem{trace}
		default:
			writeJSONForRequest(ctx, w, http.StatusConflict, map[string]any{"error": "当前状态不能恢复该操作"})
			return
		}
		if snap := h.findTaskSnapshot(ses, pa.TaskID); snap != nil {
			fields["task"] = snap
		}
	}

	reply, _ := fields["reply"].(string)
	decisionMessage := actionDecisionUserMessage(requestedDecision)
	ses.History = append(ses.History,
		Message{Role: "user", Content: decisionMessage},
		Message{Role: "assistant", Content: reply},
	)
	if isBrowserUserTurn(ctx) {
		reply = browserVisibleReply(reply)
		scrubBrowserReplyHistory(ses)
		fields["reply"] = reply
	}
	if err := h.saveSession(ctx, req.SessionID, ses); err != nil {
		if h.log != nil {
			h.log.Error("save session", "sid", req.SessionID, "err", err)
		}
		writeJSONForRequest(ctx, w, http.StatusInternalServerError, map[string]any{"error": "会话状态保存失败"})
		return
	}
	if reply != "" {
		if archiveErr := h.archiveTurn(req.SessionID, tenantID, identity.ActorSubjectID, decisionMessage, reply); archiveErr != nil && h.log != nil {
			h.log.Error("archive messages", "sid", req.SessionID, "err", archiveErr)
		}
	}
	body := chatResponseBodyForRequest(ctx, &TurnTelemetry{Runtime: h.runtimeMetadata(), TurnStage: "action"}, req.SessionID, ses, fields)
	writeJSONForRequest(ctx, w, http.StatusOK, body)
}

// handleTasks handles GET /tasks?session_id=...: a refresh/reconnect snapshot
// of the session's status-bar tasks and pending action cards.
func (h *Handler) handleTasks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	sid := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if sid == "" || utf8.RuneCountInString(sid) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "session_id 无效"})
		return
	}
	var wantTenant uint64
	if raw := strings.TrimSpace(r.URL.Query().Get("tenant_id")); raw != "" {
		if n, err := strconv.ParseUint(raw, 10, 64); err == nil {
			wantTenant = n
		}
	}
	identity, ok := h.resolveIdentity(w, r, wantTenant)
	if !ok {
		return
	}
	ctx := withRequestIdentity(r.Context(), identity)
	if h.st != nil {
		if err := h.st.RecordSession(ctx, sid, identity.TenantID, identity.APIKeyID, identity.ActorSubjectID); err != nil {
			if errors.Is(err, store.ErrSessionTenantMismatch) {
				writeJSONForRequest(ctx, w, http.StatusForbidden, map[string]any{"error": "无权访问该客服会话"})
			} else {
				writeJSONForRequest(ctx, w, http.StatusServiceUnavailable, map[string]any{"error": "会话服务暂不可用"})
			}
			return
		}
	}
	unlock, lockErr := h.lockSession(ctx, sid)
	if lockErr != nil {
		status, message := sessionLockErrorStatus(lockErr)
		writeJSONForRequest(ctx, w, status, map[string]any{"error": message})
		return
	}
	defer unlock()
	if h.rdb == nil {
		writeJSONForRequest(ctx, w, http.StatusServiceUnavailable, map[string]any{"error": "会话服务暂不可用"})
		return
	}
	ses, err := h.loadSession(ctx, sid)
	if err != nil {
		writeJSONForRequest(ctx, w, http.StatusInternalServerError, map[string]any{"error": "session 读取失败"})
		return
	}
	ses.normalizePending()
	recovered := h.recoverInterruptedActions(ctx, sid, identity.TenantID, ses)
	ensured := h.ensurePendingTaskSnapshots(ctx, sid, identity.TenantID, ses)
	expired, _ := h.expirePendingActions(ctx, sid, identity.TenantID, ses, "", time.Now())
	if recovered || ensured || len(expired) > 0 {
		if saveErr := h.saveSession(ctx, sid, ses); saveErr != nil {
			if h.log != nil {
				h.log.Error("save session", "sid", sid, "err", saveErr)
			}
			writeJSONForRequest(ctx, w, http.StatusServiceUnavailable, map[string]any{"error": "会话状态保存失败"})
			return
		}
	}
	body := chatResponseBodyForRequest(ctx, &TurnTelemetry{Runtime: h.runtimeMetadata(), TurnStage: "tasks"}, sid, ses, nil)
	writeJSONForRequest(ctx, w, http.StatusOK, body)
}

func actionNowPtr() *time.Time {
	now := time.Now()
	return &now
}
