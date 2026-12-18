package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/services/agent/subagents/actionstate"
)

const (
	actionStatusPendingConfirmation = "pending_confirmation"
	actionStatusPaused              = "paused"
	actionStatusExecuting           = "executing"
	actionStatusSucceeded           = "succeeded"
	actionStatusFailed              = "failed"
	actionStatusCancelled           = "cancelled"
	actionStatusExpired             = "expired"

	cancelPolicyBeforeExecute = "cancel_before_execute"
	actionRecordTTL           = 24 * time.Hour
)

func (s *Service) createPendingAction(ctx context.Context, req a2a.SkillRequest, skillID, tool string, args map[string]any, preview string) (a2a.SkillResult, error) {
	actionID, err := actionstate.NewActionID()
	if err != nil {
		return a2a.SkillResult{}, err
	}
	level, irreversible := writeConfirmationPolicy(tool)
	now := s.now()
	rec := actionstate.Record{
		ActionID:          actionID,
		Skill:             skillID,
		Tool:              tool,
		SubjectID:         req.Caller.SubjectID,
		SessionID:         req.Caller.SessionID,
		WorkspaceID:       req.Caller.WorkspaceID,
		TaskID:            req.TaskID,
		Preview:           preview,
		Args:              args,
		IdemKey:           "billing-" + actionstate.RandomHex(16),
		Status:            actionStatusPendingConfirmation,
		CancelPolicy:      cancelPolicyBeforeExecute,
		ConfirmationLevel: level,
		Irreversible:      irreversible,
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
		ExpiresAt:         "",
		CancelPolicy:      rec.CancelPolicy,
		ConfirmationLevel: rec.ConfirmationLevel,
		Irreversible:      rec.Irreversible,
		Args:              rec.Args,
	}
	data, err := json.Marshal(output)
	if err != nil {
		return a2a.SkillResult{}, fmt.Errorf("encode billing confirmation: %w", err)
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

func writeConfirmationPolicy(tool string) (int, bool) {
	if tool == ToolRefundRecharge {
		return 2, true
	}
	return 1, false
}

// HandleActionDecision advances a billing subagent-owned action through
// confirm/cancel/pause/resume. Caller session, workspace and subject must match
// the action record.
func (s *Service) HandleActionDecision(ctx context.Context, caller a2a.CallerContext, req a2a.ActionDecisionRequest) (a2a.ActionDecisionResult, error) {
	if s == nil || s.actions == nil {
		return a2a.ActionDecisionResult{}, fmt.Errorf("计费子 Agent 未配置")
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
		rec.IdemKey = ""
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
		return s.decideConfirm(ctx, &rec, req, now)
	case "resume":
		return s.decideResume(ctx, &rec, req, now)
	case "pause":
		return s.decidePause(ctx, &rec, now)
	case "cancel":
		return s.decideCancel(ctx, &rec, now)
	default:
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorInvalidState, "不支持的操作决策"), nil
	}
}

func (s *Service) decideConfirm(ctx context.Context, rec *actionstate.Record, req a2a.ActionDecisionRequest, now time.Time) (a2a.ActionDecisionResult, error) {
	if rec.Status == actionStatusSucceeded {
		return actionResult(rec.ActionID, rec.Status, "", rec.ResultMessage), nil
	}
	if rec.Status == actionStatusPaused {
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorInvalidState, "操作已暂停，请先恢复后再确认"), nil
	}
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
	return s.executeAction(ctx, rec, req, now)
}

func (s *Service) decideResume(ctx context.Context, rec *actionstate.Record, req a2a.ActionDecisionRequest, now time.Time) (a2a.ActionDecisionResult, error) {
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
		return s.executeAction(ctx, rec, req, now)
	default:
		return actionResult(rec.ActionID, rec.Status, a2a.ActionErrorInvalidState, "当前状态不能恢复该操作"), nil
	}
}

func (s *Service) decidePause(ctx context.Context, rec *actionstate.Record, now time.Time) (a2a.ActionDecisionResult, error) {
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

func (s *Service) decideCancel(ctx context.Context, rec *actionstate.Record, now time.Time) (a2a.ActionDecisionResult, error) {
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
		rec.IdemKey = ""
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

func (s *Service) checkSecondaryConfirmation(ctx context.Context, rec *actionstate.Record, req a2a.ActionDecisionRequest) (a2a.ActionDecisionResult, bool) {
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

func (s *Service) executeAction(ctx context.Context, rec *actionstate.Record, req a2a.ActionDecisionRequest, now time.Time) (a2a.ActionDecisionResult, error) {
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
	result, err := s.tools.Run(ctx, rec.Tool, rec.Args, rec.WorkspaceID, rec.IdemKey)
	if err != nil {
		message := "执行失败：" + err.Error() + "账户已恢复到未处理状态。"
		rec.Status = actionStatusFailed
		rec.Retryable = true
		rec.ResultMessage = message
		rec.UpdatedAt = s.now()
		if saveErr := s.actions.Save(ctx, *rec, actionRecordTTL); saveErr != nil {
			return a2a.ActionDecisionResult{}, saveErr
		}
		s.recordActionEvent(ctx, *rec, "action.failed", map[string]any{"retryable": true})
		result := actionResult(rec.ActionID, actionStatusFailed, "", message)
		result.Retryable = rec.Retryable
		return result, nil
	}
	rec.Status = actionStatusSucceeded
	rec.Retryable = false
	rec.ResultMessage = result
	rec.IdemKey = ""
	rec.UpdatedAt = s.now()
	if err := s.actions.Save(ctx, *rec, actionRecordTTL); err != nil {
		return a2a.ActionDecisionResult{}, err
	}
	s.recordActionEvent(ctx, *rec, "action.succeeded", nil)
	return actionResult(rec.ActionID, actionStatusSucceeded, "", result), nil
}

func actionOwned(rec actionstate.Record, caller a2a.CallerContext) bool {
	if rec.WorkspaceID == 0 || rec.WorkspaceID != caller.WorkspaceID {
		return false
	}
	if rec.SessionID == "" || rec.SessionID != caller.SessionID {
		return false
	}
	return rec.SubjectID == caller.SubjectID || adminCaller(caller)
}

func adminCaller(caller a2a.CallerContext) bool {
	if caller.Source != "agent_admin" {
		return false
	}
	for _, role := range caller.Roles {
		if role == "admin" {
			return true
		}
	}
	return false
}

func actionExpired(rec actionstate.Record, now time.Time) bool {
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

func (s *Service) recordActionEvent(ctx context.Context, rec actionstate.Record, eventType string, detail map[string]any) {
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
	_ = s.events.RecordActionEvent(ctx, actionstate.Event{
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
