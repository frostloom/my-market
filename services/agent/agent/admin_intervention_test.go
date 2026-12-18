package agent

import (
	"context"
	"net/http"
	"testing"

	"github.com/frostloom/my-market/services/billing/store"
)

func TestAdminActionInterventionTerminateRetryCompensate(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	h.SetAdminAccess("test-internal", 1)
	ctx := context.Background()
	adminHeaders := map[string]string{
		"X-Agent-Internal": "test-internal",
		"X-Agent-Tenant":   "42",
		"X-Agent-Subject":  "admin-1",
	}

	ses := &session{}
	h.llm = &scriptedLLM{steps: []*Message{toolCallMsg("a1", "recharge", `{"amount_money":100}`)}}
	if _, _, err := h.process(ctx, "sid-admin-terminate", 42, "帮我充值100元", ses); err != nil {
		t.Fatalf("preview: %v", err)
	}
	if err := h.saveSession(ctx, "sid-admin-terminate", ses); err != nil {
		t.Fatal(err)
	}
	pa := ses.PendingAction
	if pa == nil {
		t.Fatal("missing pending action")
	}

	w, _ := postActionRequest(t, h, map[string]string{"Authorization": "Bearer sk-test-key-1"}, map[string]any{
		"session_id": "sid-admin-terminate", "action_id": pa.ActionID, "decision": "terminate",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("non-admin terminate status = %d body=%s, want 400", w.Code, w.Body.String())
	}
	w, _ = postActionRequest(t, h, adminHeaders, map[string]any{
		"session_id": "sid-admin-terminate", "action_id": pa.ActionID, "decision": "retry",
	})
	if w.Code != http.StatusConflict {
		t.Fatalf("admin retry pending status = %d body=%s, want 409", w.Code, w.Body.String())
	}
	w, _ = postActionRequest(t, h, adminHeaders, map[string]any{
		"session_id": "sid-admin-terminate", "action_id": pa.ActionID, "decision": "compensate",
	})
	if w.Code != http.StatusConflict {
		t.Fatalf("admin compensate status = %d body=%s, want 409", w.Code, w.Body.String())
	}
	w, out := postActionRequest(t, h, adminHeaders, map[string]any{
		"session_id": "sid-admin-terminate", "action_id": pa.ActionID, "decision": "terminate",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("admin terminate status = %d body=%s", w.Code, w.Body.String())
	}
	task, _ := out["task"].(map[string]any)
	if task["state"] != actionStatusCancelled {
		t.Fatalf("task after terminate = %v", task)
	}
	events, err := h.st.ListAgentActionEvents(ctx, store.AgentActionEventQuery{SessionID: "sid-admin-terminate"})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, ev := range events.Items {
		seen[ev.EventType] = ev.ActorSubjectID
	}
	for _, want := range []string{"action.admin_compensate_rejected", "action.admin_terminated"} {
		if seen[want] != "admin-1" {
			t.Fatalf("event %s actor = %q, want admin-1 (events=%+v)", want, seen[want], events.Items)
		}
	}

	// Admin retry of a retryable failure re-runs the single-step action once.
	ses2 := &session{}
	h.llm = &scriptedLLM{steps: []*Message{toolCallMsg("a2", "recharge", `{"amount_money":100}`)}}
	if _, _, err := h.process(ctx, "sid-admin-retry", 42, "帮我充值100元", ses2); err != nil {
		t.Fatalf("preview retry: %v", err)
	}
	pa2 := ses2.PendingAction
	pa2.Status = actionStatusFailed
	pa2.Retryable = true
	if err := h.saveSession(ctx, "sid-admin-retry", ses2); err != nil {
		t.Fatal(err)
	}
	w, out = postActionRequest(t, h, adminHeaders, map[string]any{
		"session_id": "sid-admin-retry", "action_id": pa2.ActionID, "decision": "retry",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("admin retry status = %d body=%s", w.Code, w.Body.String())
	}
	task, _ = out["task"].(map[string]any)
	if task["state"] != actionStatusSucceeded {
		t.Fatalf("task after retry = %v", task)
	}
	events, err = h.st.ListAgentActionEvents(ctx, store.AgentActionEventQuery{SessionID: "sid-admin-retry"})
	if err != nil {
		t.Fatal(err)
	}
	foundRetry := false
	for _, ev := range events.Items {
		if ev.EventType == "action.admin_retried" && ev.ActorSubjectID == "admin-1" {
			foundRetry = true
		}
	}
	if !foundRetry {
		t.Fatalf("missing action.admin_retried event: %+v", events.Items)
	}
}
