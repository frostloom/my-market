package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
)

const (
	subagentConfirmationArtifact        = "commerce_confirmation"
	billingSubagentConfirmationArtifact = "billing_confirmation"
)

type subagentConfirmation struct {
	Summary           string         `json:"summary"`
	ActionID          string         `json:"action_id"`
	Status            string         `json:"status"`
	ExpiresAt         string         `json:"expires_at"`
	CancelPolicy      string         `json:"cancel_policy"`
	ConfirmationLevel int            `json:"confirmation_level"`
	Irreversible      bool           `json:"irreversible"`
	Args              map[string]any `json:"args"`
}

func parseSubagentConfirmation(skill a2a.Skill, task *a2a.Task) (subagentConfirmation, time.Time, error) {
	var zero subagentConfirmation
	if task == nil || task.State != a2a.TaskInputRequired || len(task.Artifacts) != 1 {
		return zero, time.Time{}, errors.New("a2a: confirmation task must return one artifact")
	}
	artifact := task.Artifacts[0]
	expectedArtifact := subagentConfirmationArtifact
	if isBillingWriteTool(skill.ReplacesLocalTool) {
		expectedArtifact = billingSubagentConfirmationArtifact
	}
	if artifact.Name != expectedArtifact {
		return zero, time.Time{}, fmt.Errorf("a2a: unexpected artifact %q", artifact.Name)
	}
	if err := a2a.ValidateObject(skill.OutputSchema, artifact.Data); err != nil {
		return zero, time.Time{}, err
	}
	var out subagentConfirmation
	if err := json.Unmarshal(artifact.Data, &out); err != nil {
		return zero, time.Time{}, fmt.Errorf("decode confirmation artifact: %w", err)
	}
	out.ActionID = strings.TrimSpace(out.ActionID)
	if out.ActionID == "" || len(out.ActionID) > 64 {
		return zero, time.Time{}, errors.New("a2a: confirmation action_id is invalid")
	}
	if strings.TrimSpace(out.Summary) == "" {
		return zero, time.Time{}, errors.New("a2a: confirmation summary is empty")
	}
	if out.Status != actionStatusPendingConfirmation {
		return zero, time.Time{}, fmt.Errorf("a2a: confirmation status %q is not pending", out.Status)
	}
	var expiresAt time.Time
	if strings.TrimSpace(out.ExpiresAt) != "" {
		parsed, err := time.Parse(time.RFC3339, out.ExpiresAt)
		if err != nil {
			return zero, time.Time{}, fmt.Errorf("a2a: invalid confirmation expiry: %w", err)
		}
		expiresAt = parsed
	} else if expectedArtifact != billingSubagentConfirmationArtifact {
		return zero, time.Time{}, errors.New("a2a: confirmation expiry is required")
	}
	if out.CancelPolicy == "" {
		out.CancelPolicy = cancelPolicyBeforeExecute
	}
	if out.ConfirmationLevel <= 0 {
		out.ConfirmationLevel = 1
	}
	if out.Args == nil {
		out.Args = map[string]any{}
	}
	return out, expiresAt, nil
}

// runSubagentWritePreview calls a remote write skill, which creates and owns a
// pending action, then materializes only the opaque card reference and display
// data in the main agent's session.
func (h *Handler) runSubagentWritePreview(ctx context.Context, sessionID string, tenantID uint64, ses *session, tc ToolCall, args map[string]any, name, agentID, skillID, explanation string, trace *[]traceItem) subagentToolOutcome {
	started := time.Now()
	skill, ok := h.subagents.skillDefinition(agentID, skillID)
	if !ok {
		return h.subagentFailure(ctx, sessionID, tenantID, tc, args, name, started, trace)
	}
	localTool := skill.ReplacesLocalTool
	if localTool == "" {
		localTool = name
	}
	if isBillingTool(localTool) && !h.billingRemoteToolAllowed(ctx, localTool) {
		result := "错误：当前对话中没有启用该工具"
		h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "failure")
		*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: result, Phase: "preview", Outcome: "failure", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
		return subagentToolOutcome{toolResult: result}
	}
	if clarification := writeProposalClarification(localTool, lastUserMsg(ses)); clarification != "" {
		return subagentToolOutcome{reply: clarification}
	}
	raw := json.RawMessage(strings.TrimSpace(tc.Function.Arguments))
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	raw = normalizeCommerceRemoteInput(skill, raw)
	if err := a2a.ValidateObject(skill.InputSchema, raw); err != nil {
		result := subagentInvalidParamsReply
		h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "failure")
		*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: result, Phase: "preview", Outcome: "failure", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
		return subagentToolOutcome{toolResult: result}
	}
	if skillRequiresCommerceBuyer(skill) {
		runtime := commerceRuntimeFrom(ctx)
		if runtime == nil {
			result := "操作不可执行：" + commerceUnavailable()
			h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "failure")
			*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: result, Phase: "preview", Outcome: "failure", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
			return subagentToolOutcome{toolResult: result}
		}
		ctx = a2a.WithBuyerToken(ctx, runtime.token)
	}
	caller := callerContextForTurn(ctx, sessionID, tenantID)
	task, err := h.subagents.Invoke(ctx, caller, agentID, skillID, raw)
	if err != nil {
		return h.subagentFailure(ctx, sessionID, tenantID, tc, args, name, started, trace)
	}
	if task.State == a2a.TaskFailed && task.Error != nil && task.Error.Code == a2a.TaskErrorCodeUserFacing {
		message := strings.TrimSpace(task.StatusMessage)
		if message != "" {
			result := "操作不可执行：" + message
			h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "failure")
			*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: result, Phase: "preview", Outcome: "failure", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
			return subagentToolOutcome{toolResult: result}
		}
	}
	confirmation, expiresAt, err := parseSubagentConfirmation(skill, task)
	if err != nil {
		return h.subagentFailure(ctx, sessionID, tenantID, tc, args, name, started, trace)
	}
	preview := strings.TrimSpace(confirmation.Summary)
	if h.jev != nil && h.usesJevWriteGuard() {
		allowed, reason := h.guardWrite(ctx, tenantID, localTool, args, lastUserMsg(ses))
		if !allowed {
			_, _ = h.decideSubagentAction(ctx, sessionID, tenantID, agentID, confirmation.ActionID, "cancel", false, 0)
			if stats := turnTelemetry(ctx); stats != nil {
				stats.JevBlocked = true
			}
			result := reason
			h.audit(ctx, sessionID, tenantID, name, args, false, preview, result, "blocked",
				fmt.Sprintf(`{"engine":"jev","decision":"block","reason":%q}`, reason))
			*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, Confirmed: false, Preview: preview, Result: result})
			return subagentToolOutcome{reply: result}
		}
	}
	oldActive := ses.PendingAction
	hadPending := len(ses.pendingList()) > 0
	pa := &pendingAction{
		Tool:              localTool,
		Args:              confirmation.Args,
		Preview:           preview,
		TenantID:          tenantID,
		ActionID:          confirmation.ActionID,
		RemoteAgent:       agentID,
		RemoteSkill:       skillID,
		CancelPolicy:      confirmation.CancelPolicy,
		ConfirmationLevel: confirmation.ConfirmationLevel,
		Irreversible:      confirmation.Irreversible,
	}
	if !expiresAt.IsZero() {
		expires := expiresAt
		pa.ExpiresAt = &expires
	}
	ensureActionMetadata(pa)
	if agentID != "" {
		pa.Subagent = agentID
	}
	ses.addPending(pa)
	h.updateActionTask(ctx, sessionID, tenantID, ses, pa, actionStatusPendingConfirmation, "", "", false)
	h.recordActionEvent(ctx, sessionID, tenantID, pa, "card.created", actionStatusPendingConfirmation, map[string]any{
		"subagent":           pa.Subagent,
		"confirmation_level": secondaryConfirmationLevel(pa),
		"irreversible":       requiresSecondaryConfirmation(pa),
		"remote":             true,
	})
	h.audit(ctx, sessionID, tenantID, name, args, false, preview, "pending_confirmation", "pending")
	*trace = append(*trace, traceItem{
		Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(confirmation.Args),
		Confirmed: false, Preview: preview, Result: "等待确认", Phase: "preview", Outcome: "pending",
		DurationMS: float64(time.Since(started)) / float64(time.Millisecond),
	})
	pendingReply := pendingConfirmationReply(pa, oldActive, hadPending)
	explanation = sanitizeReply(explanation)
	if localTool == "recharge" && rechargeCompletion.MatchString(explanation) {
		explanation = "本次仅生成充值预览，尚未执行。"
	}
	if localTool == "refund_recharge" && refundCompletion.MatchString(explanation) {
		explanation = "本次仅生成退款预览，尚未执行。"
	}
	if h.cashBalanceClaimNeedsRead(explanation, *trace) {
		explanation = "本轮未能核实当前现金余额。"
	}
	if explanation != "" && !confirmationInvitation.MatchString(explanation) {
		pendingReply = explanation + "\n" + pendingReply
	}
	return subagentToolOutcome{reply: pendingReply}
}

func (h *Handler) decideSubagentAction(ctx context.Context, sessionID string, tenantID uint64, agentID, actionID, decision string, acknowledged bool, level int) (*a2a.ActionDecisionResult, error) {
	if !h.subagentsEnabled || h.subagents == nil {
		return nil, errors.New("subagent action routing is disabled")
	}
	if runtime := commerceRuntimeFrom(ctx); runtime != nil {
		ctx = a2a.WithBuyerToken(ctx, runtime.token)
	}
	caller := callerContextForTurn(ctx, sessionID, tenantID)
	return h.subagents.DecideAction(ctx, caller, agentID, a2a.ActionDecisionRequest{
		ActionID:                 actionID,
		Decision:                 decision,
		AcknowledgedIrreversible: acknowledged,
		ConfirmationLevel:        level,
	})
}
