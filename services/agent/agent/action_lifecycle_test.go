package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func postActionRequest(t *testing.T, h *Handler, headers map[string]string, body map[string]any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/actions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

func TestPendingActionCardsExposeLifecycleMetadataAndKeepLegacyMirror(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	ctx := context.Background()
	ses := &session{}

	h.llm = &scriptedLLM{steps: []*Message{toolCallMsg("a1", "recharge", `{"amount_money":100}`)}}
	if _, _, err := h.process(ctx, "sid-two-cards", 42, "帮我充值100元", ses); err != nil {
		t.Fatalf("preview 1: %v", err)
	}
	first := ses.PendingAction
	h.llm = &scriptedLLM{steps: []*Message{toolCallMsg("a2", "recharge", `{"amount_money":200}`)}}
	reply, _, err := h.process(ctx, "sid-two-cards", 42, "另外充值200元", ses)
	if err != nil {
		t.Fatalf("preview 2: %v", err)
	}
	if ses.PendingAction != first {
		t.Fatal("legacy active pending changed instead of preserving the first card")
	}
	if len(ses.PendingActions) != 2 || !strings.Contains(reply, "取消") {
		t.Fatalf("pending cards = %d reply=%q", len(ses.PendingActions), reply)
	}
	body := chatResponseBodyForRequest(ctx, &TurnTelemetry{}, "sid-two-cards", ses, map[string]any{"reply": reply})
	raw, _ := json.Marshal(body)
	for _, leak := range []string{"idem_key", "commerce_token", "tenant_id"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("response leaked %q: %s", leak, raw)
		}
	}
	var decoded struct {
		PendingAction  map[string]any   `json:"pending_action"`
		PendingActions []map[string]any `json:"pending_actions"`
		Tasks          []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	for key := range decoded.PendingAction {
		if key != "tool" && key != "args" && key != "preview" && key != "expires_at" {
			t.Fatalf("legacy pending_action leaked %s: %v", key, decoded.PendingAction)
		}
	}
	if len(decoded.PendingActions) != 2 {
		t.Fatalf("pending_actions = %v", decoded.PendingActions)
	}
	card := decoded.PendingActions[1]
	for _, key := range []string{"pending_id", "action_id", "subagent", "tool", "args", "preview", "status", "cancel_policy", "confirmation_level", "irreversible", "display_name", "running_label", "task_id"} {
		if _, ok := card[key]; !ok {
			t.Fatalf("card missing %s: %v", key, card)
		}
	}
	if card["status"] != actionStatusPendingConfirmation || card["subagent"] != "billing" || card["running_label"] != "等待确认" {
		t.Fatalf("card = %v", card)
	}
	if len(decoded.Tasks) != 2 {
		t.Fatalf("tasks = %v, want two snapshots", decoded.Tasks)
	}
	for _, task := range decoded.Tasks {
		if task["visible_state"] != "awaiting_confirmation" || task["display_name"] == "" {
			t.Fatalf("task snapshot = %v", task)
		}
	}
}

func TestStructuredActionConfirmSecondaryConfirmationAndAudit(t *testing.T) {
	h, fa, db, done := newAgentHandler(t)
	defer done()
	ctx := context.Background()
	ses := &session{}
	h.llm = &scriptedLLM{steps: []*Message{toolCallMsg("r1", "refund_recharge", `{"amount_money":100}`)}}
	previewReply, _, err := h.process(ctx, "sid-refund-secondary", 42, "退款100元", ses)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !strings.Contains(previewReply, "二次确认") || strings.Contains(previewReply, "请回复「确认」执行") {
		t.Fatalf("irreversible preview reply misleads user: %q", previewReply)
	}
	if err := h.saveSession(ctx, "sid-refund-secondary", ses); err != nil {
		t.Fatal(err)
	}
	pa := ses.PendingAction
	if pa == nil || !requiresSecondaryConfirmation(pa) || secondaryConfirmationLevel(pa) != 2 {
		t.Fatalf("pending = %+v, want irreversible level 2", pa)
	}
	h.llm = &scriptedLLM{}
	// Natural-language confirmation must not authorize an irreversible action.
	reply, _, err := h.process(ctx, "sid-refund-secondary", 42, "确认", ses)
	if err != nil || !strings.Contains(reply, "二次确认") || ses.PendingAction != pa {
		t.Fatalf("natural-language confirm bypassed secondary confirmation: reply=%q pending=%+v err=%v", reply, ses.PendingAction, err)
	}
	if err := h.saveSession(ctx, "sid-refund-secondary", ses); err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{"Authorization": "Bearer sk-test-key-1"}

	w, out := postActionRequest(t, h, headers, map[string]any{
		"session_id": "sid-refund-secondary", "action_id": pa.ActionID, "decision": "confirm",
	})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "二次确认") {
		t.Fatalf("missing acknowledgement status=%d body=%s", w.Code, w.Body.String())
	}
	if len(fa.posts) != 0 {
		t.Fatalf("refund executed without secondary confirmation: %+v", fa.posts)
	}
	w, _ = postActionRequest(t, h, headers, map[string]any{
		"session_id": "sid-refund-secondary", "action_id": pa.ActionID, "decision": "confirm",
		"acknowledged_irreversible": true, "confirmation_level": 1,
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("low confirmation level status=%d body=%s", w.Code, w.Body.String())
	}
	if len(fa.posts) != 0 {
		t.Fatalf("refund executed with insufficient level: %+v", fa.posts)
	}
	w, out = postActionRequest(t, h, headers, map[string]any{
		"session_id": "sid-refund-secondary", "action_id": pa.ActionID, "decision": "confirm",
		"acknowledged_irreversible": true, "confirmation_level": 2,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("confirm status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(out["reply"].(string), "退款成功") {
		t.Fatalf("reply = %v", out["reply"])
	}
	if out["pending_confirm"] != false {
		t.Fatalf("pending_confirm = %v", out["pending_confirm"])
	}
	task, _ := out["task"].(map[string]any)
	if task == nil || task["state"] != actionStatusSucceeded || task["visible_state"] != "succeeded" || task["confirmation_level"] != float64(2) {
		t.Fatalf("task = %v", task)
	}
	if len(fa.posts) != 1 || fa.posts[0].Path != "/admin/recharge/refund" {
		t.Fatalf("refund posts = %+v", fa.posts)
	}
	reloaded, err := h.loadSession(ctx, "sid-refund-secondary")
	if err != nil || len(reloaded.History) < 3 {
		t.Fatalf("session history after card confirm = %+v err=%v", reloaded, err)
	}
	lastUser := reloaded.History[len(reloaded.History)-2]
	lastAssistant := reloaded.History[len(reloaded.History)-1]
	if lastUser.Role != "user" || lastUser.Content != "确认执行该操作。" || lastAssistant.Role != "assistant" || !strings.Contains(lastAssistant.Content, "退款成功") {
		t.Fatalf("history tail = %+v", reloaded.History[len(reloaded.History)-2:])
	}
	var archived int64
	if err := db.Table("agent_messages").Where("session_id = ?", "sid-refund-secondary").Count(&archived).Error; err != nil {
		t.Fatalf("count archive: %v", err)
	}
	if archived < 2 {
		t.Fatalf("archived messages = %d, want decision turn archived", archived)
	}
	events := []string{"card.created", "action.secondary_confirmation_rejected", "card.secondary_confirmed", "card.confirmed", "action.executing", "action.succeeded"}
	for _, eventType := range events {
		var n int64
		if err := db.Table("agent_action_events").Where("session_id = ? AND action_id = ? AND event_type = ?", "sid-refund-secondary", pa.ActionID, eventType).Count(&n).Error; err != nil {
			t.Fatalf("count event %s: %v", eventType, err)
		}
		if n == 0 {
			t.Fatalf("missing action event %s", eventType)
		}
	}
	var stored struct{ State string }
	if err := db.Table("agent_tasks").Where("task_id = ?", pa.TaskID).Take(&stored).Error; err != nil {
		t.Fatalf("load agent task: %v", err)
	}
	if stored.State != actionStatusSucceeded {
		t.Fatalf("persisted task state = %q", stored.State)
	}
	// Replaying a completed action must not execute it twice.
	w, _ = postActionRequest(t, h, headers, map[string]any{
		"session_id": "sid-refund-secondary", "action_id": pa.ActionID, "decision": "confirm",
		"acknowledged_irreversible": true, "confirmation_level": 2,
	})
	if w.Code == http.StatusOK || len(fa.posts) != 1 {
		t.Fatalf("replayed action status=%d posts=%d body=%s", w.Code, len(fa.posts), w.Body.String())
	}
}

func TestStructuredActionPauseResumeCancelAndMultiplePending(t *testing.T) {
	h, fake, token, done := newFrontendCommerceHandler(t)
	defer done()
	headers := map[string]string{"Authorization": "Bearer " + token}
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("c1", "add_to_cart", `{"product_id":101,"quantity":2}`),
		toolCallMsg("c2", "add_to_cart", `{"product_id":101,"quantity":1}`),
	}}
	w, out := postFrontendChat(t, h, map[string]any{"message": "加购物车"}, headers)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", w.Code, w.Body.String())
	}
	sid, _ := out["session_id"].(string)
	if cards, _ := out["pending_actions"].([]any); len(cards) != 1 {
		t.Fatalf("first pending_actions = %v", out["pending_actions"])
	}
	w, out = postFrontendChat(t, h, map[string]any{"session_id": sid, "message": "再加一件"}, headers)
	if w.Code != http.StatusOK {
		t.Fatalf("second preview status=%d body=%s", w.Code, w.Body.String())
	}
	cards, _ := out["pending_actions"].([]any)
	if len(cards) != 2 {
		t.Fatalf("pending_actions = %v, want two cards", out["pending_actions"])
	}
	firstID := cards[0].(map[string]any)["action_id"].(string)
	secondID := cards[1].(map[string]any)["action_id"].(string)

	// Natural-language confirm is ambiguous with multiple pending cards and executes nothing.
	w, out = postFrontendChat(t, h, map[string]any{"session_id": sid, "message": "确认"}, headers)
	if w.Code != http.StatusOK || !strings.Contains(out["reply"].(string), "多个") {
		t.Fatalf("multi-card confirm status=%d body=%s", w.Code, w.Body.String())
	}
	if got := frontendCartWriteCount(fake); got != 0 {
		t.Fatalf("multi-card NL confirm wrote cart %d times", got)
	}

	w, out = postActionRequest(t, h, headers, map[string]any{
		"session_id": sid, "action_id": firstID, "decision": "pause",
	})
	if w.Code != http.StatusOK || !strings.Contains(out["reply"].(string), "已暂停") {
		t.Fatalf("pause status=%d body=%s", w.Code, w.Body.String())
	}
	pausedCards, _ := out["pending_actions"].([]any)
	if pausedCards[0].(map[string]any)["status"] != actionStatusPaused {
		t.Fatalf("paused card = %v", pausedCards[0])
	}
	// Legacy natural-language confirm refuses a paused card.
	w, out = postFrontendChat(t, h, map[string]any{"session_id": sid, "message": "确认"}, headers)
	if w.Code != http.StatusOK || !strings.Contains(out["reply"].(string), "多个") {
		t.Fatalf("multi-card confirm after pause status=%d body=%s", w.Code, w.Body.String())
	}

	w, out = postActionRequest(t, h, headers, map[string]any{
		"session_id": sid, "action_id": firstID, "decision": "resume",
	})
	if w.Code != http.StatusOK || !strings.Contains(out["reply"].(string), "已恢复") {
		t.Fatalf("resume status=%d body=%s", w.Code, w.Body.String())
	}
	w, out = postActionRequest(t, h, headers, map[string]any{
		"session_id": sid, "action_id": firstID, "decision": "cancel",
	})
	if w.Code != http.StatusOK || !strings.Contains(out["reply"].(string), "已取消") {
		t.Fatalf("cancel status=%d body=%s", w.Code, w.Body.String())
	}
	remaining, _ := out["pending_actions"].([]any)
	if len(remaining) != 1 || remaining[0].(map[string]any)["action_id"] != secondID {
		t.Fatalf("remaining cards = %v", out["pending_actions"])
	}
	if got := frontendCartWriteCount(fake); got != 0 {
		t.Fatalf("pause/resume/cancel wrote cart %d times", got)
	}

	// Confirming the remaining card executes only that action.
	w, out = postActionRequest(t, h, headers, map[string]any{
		"session_id": sid, "action_id": secondID, "decision": "confirm",
	})
	if w.Code != http.StatusOK || !strings.Contains(out["reply"].(string), "已加入购物车") {
		t.Fatalf("confirm remaining status=%d body=%s", w.Code, w.Body.String())
	}
	if out["pending_confirm"] != false || out["pending_action"] != nil {
		t.Fatalf("pending envelope after confirm = %v", out)
	}
	for _, hidden := range []string{"trace", "telemetry"} {
		if _, present := out[hidden]; present {
			t.Fatalf("browser action response exposed %s: %v", hidden, out)
		}
	}
	if got := frontendCartWriteCount(fake); got != 1 {
		t.Fatalf("cart writes = %d, want 1", got)
	}
}

func TestTaskSnapshotEndpointAndSSETaskEvent(t *testing.T) {
	h, fake, token, done := newFrontendCommerceHandler(t)
	defer done()

	// Streaming preview emits a task event before done.
	raw, _ := json.Marshal(map[string]any{"message": "把商品101加两件到购物车", "stream": true})
	req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status=%d body=%s", rec.Code, rec.Body.String())
	}
	events := parseSSE(t, rec.Body.String())
	var taskEvent, doneEvent map[string]any
	sid := ""
	for _, ev := range events {
		switch ev.name {
		case "task":
			taskEvent = ev.data
			if s, _ := ev.data["session_id"].(string); s != "" {
				sid = s
			}
		case "done":
			doneEvent = ev.data
			if s, _ := ev.data["session_id"].(string); s != "" {
				sid = s
			}
		}
	}
	if taskEvent == nil || doneEvent == nil || sid == "" {
		t.Fatalf("SSE events = %+v, want task and done", events)
	}
	for _, key := range []string{"task_id", "action_id", "display_name", "running_label", "state", "visible_state", "session_id"} {
		if _, ok := taskEvent[key]; !ok {
			t.Fatalf("task SSE event missing %s: %v", key, taskEvent)
		}
	}
	if taskEvent["state"] != actionStatusPendingConfirmation || taskEvent["visible_state"] != "awaiting_confirmation" {
		t.Fatalf("task SSE event = %v", taskEvent)
	}
	if strings.Contains(rec.Body.String(), "commerce_token") || strings.Contains(rec.Body.String(), "idem_key") {
		t.Fatalf("SSE stream leaked bindings: %s", rec.Body.String())
	}

	// Refresh/reconnect snapshot API returns the same task and card.
	req = httptest.NewRequest(http.MethodGet, "/tasks?session_id="+sid, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("tasks status=%d body=%s", rec.Code, rec.Body.String())
	}
	var snapshot struct {
		SessionID      string           `json:"session_id"`
		PendingConfirm bool             `json:"pending_confirm"`
		PendingActions []map[string]any `json:"pending_actions"`
		Tasks          []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("decode tasks: %v", err)
	}
	if snapshot.SessionID != sid || !snapshot.PendingConfirm || len(snapshot.PendingActions) != 1 || len(snapshot.Tasks) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if snapshot.Tasks[0]["task_id"] != taskEvent["task_id"] || snapshot.Tasks[0]["visible_state"] != "awaiting_confirmation" {
		t.Fatalf("snapshot task = %v, SSE task = %v", snapshot.Tasks[0], taskEvent)
	}
	if strings.Contains(rec.Body.String(), "commerce_token") || strings.Contains(rec.Body.String(), "idem_key") || strings.Contains(rec.Body.String(), "tenant_id") {
		t.Fatalf("tasks snapshot leaked bindings: %s", rec.Body.String())
	}
	if got := frontendCartWriteCount(fake); got != 0 {
		t.Fatalf("task snapshot executed writes: %d", got)
	}
}

func TestTaskSnapshotRecoversInterruptedActionAndExpiresPreview(t *testing.T) {
	h, _, token, done := newFrontendCommerceHandler(t)
	defer done()
	headers := map[string]string{"Authorization": "Bearer " + token}
	w, out := postFrontendChat(t, h, map[string]any{"message": "把商品101加两件到购物车"}, headers)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", w.Code, w.Body.String())
	}
	sid, _ := out["session_id"].(string)
	ses, err := h.loadSession(context.Background(), sid)
	if err != nil || len(ses.PendingActions) != 1 {
		t.Fatalf("load session: %+v err=%v", ses, err)
	}
	pa := ses.PendingActions[0]
	pa.Status = actionStatusExecuting
	past := time.Now().Add(-time.Minute)
	pa.ExpiresAt = &past
	if err := h.saveSession(context.Background(), sid, ses); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/tasks?session_id="+sid, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("tasks status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "pending_confirm\":true") {
		t.Fatalf("expired pending still active: %s", rec.Body.String())
	}
	reloaded, err := h.loadSession(context.Background(), sid)
	if err != nil || len(reloaded.PendingActions) != 0 {
		t.Fatalf("expired pending persisted: %+v err=%v", reloaded, err)
	}
	// Confirm after expiry must be rejected, never execute the write.
	w, _ = postActionRequest(t, h, headers, map[string]any{
		"session_id": sid, "action_id": pa.ActionID, "decision": "confirm",
	})
	if w.Code == http.StatusOK {
		t.Fatalf("expired action confirmed: %s", w.Body.String())
	}
}

func TestStructuredActionDecisionPersistsRecoveredStateBeforeEarlyReturn(t *testing.T) {
	h, _, db, done := newAgentHandler(t)
	defer done()
	ctx := context.Background()
	ses := &session{}
	h.llm = &scriptedLLM{steps: []*Message{toolCallMsg("r-recover", "refund_recharge", `{"amount_money":100}`)}}
	if _, _, err := h.process(ctx, "sid-recover-state", 42, "退款100元", ses); err != nil {
		t.Fatalf("preview: %v", err)
	}
	pa := ses.PendingAction
	pa.Status = actionStatusExecuting
	if err := h.saveSession(ctx, "sid-recover-state", ses); err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{"Authorization": "Bearer sk-test-key-1"}
	w, _ := postActionRequest(t, h, headers, map[string]any{
		"session_id": "sid-recover-state", "action_id": pa.ActionID, "decision": "confirm",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing ack status=%d body=%s", w.Code, w.Body.String())
	}
	reloaded, err := h.loadSession(ctx, "sid-recover-state")
	if err != nil || len(reloaded.PendingActions) != 1 {
		t.Fatalf("reload: %+v err=%v", reloaded, err)
	}
	if got := reloaded.PendingActions[0]; got.Status != actionStatusFailed || !got.Retryable {
		t.Fatalf("recovered state not saved before early return: %+v", got)
	}
	countRecovered := func() int64 {
		var n int64
		if err := db.Table("agent_action_events").Where("session_id = ? AND action_id = ? AND event_type = ?", "sid-recover-state", pa.ActionID, "action.recovered").Count(&n).Error; err != nil {
			t.Fatalf("count recovered: %v", err)
		}
		return n
	}
	if n := countRecovered(); n != 1 {
		t.Fatalf("action.recovered events = %d, want 1", n)
	}
	w, _ = postActionRequest(t, h, headers, map[string]any{
		"session_id": "sid-recover-state", "action_id": pa.ActionID, "decision": "confirm",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("second missing ack status=%d body=%s", w.Code, w.Body.String())
	}
	if n := countRecovered(); n != 1 {
		t.Fatalf("repeated recovery event count = %d, want 1", n)
	}
}

func TestStructuredActionConfirmSerializedPerSession(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	ctx := context.Background()
	var calls atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()
	h.tb.tools["recharge"].run = func(context.Context, map[string]any, uint64, string) (string, error) {
		calls.Add(1)
		entered <- struct{}{}
		<-release
		return "充值成功：测试订单已支付。", nil
	}
	h.llm = &scriptedLLM{steps: []*Message{toolCallMsg("c-block", "recharge", `{"amount_money":100}`)}}
	ses := &session{}
	if _, _, err := h.process(ctx, "sid-action-lock", 42, "帮我充值100元", ses); err != nil {
		t.Fatalf("preview: %v", err)
	}
	pa := ses.PendingAction
	if pa == nil {
		t.Fatal("preview did not create pending action")
	}
	if err := h.saveSession(ctx, "sid-action-lock", ses); err != nil {
		t.Fatal(err)
	}
	call := func(reqCtx context.Context) (*httptest.ResponseRecorder, map[string]any) {
		raw, _ := json.Marshal(map[string]any{
			"session_id": "sid-action-lock", "action_id": pa.ActionID, "decision": "confirm",
		})
		req := httptest.NewRequest(http.MethodPost, "/actions", bytes.NewReader(raw)).WithContext(reqCtx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-test-key-1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec, _ := call(context.Background())
		firstDone <- rec
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first confirmation did not enter tool")
	}
	secondCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	secondRec, _ := call(secondCtx)
	if secondRec.Code != http.StatusConflict || !strings.Contains(secondRec.Body.String(), "处理中") {
		t.Fatalf("concurrent confirm status=%d body=%s", secondRec.Code, secondRec.Body.String())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent confirm executed tool %d times while first held", got)
	}
	releaseAll()
	select {
	case rec := <-firstDone:
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "充值成功") {
			t.Fatalf("first confirm status=%d body=%s", rec.Code, rec.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first confirmation did not finish")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("tool executed %d times, want 1", got)
	}
}

func TestLegacyNaturalLanguageConfirmRecordsCardEvent(t *testing.T) {
	h, _, db, done := newAgentHandler(t)
	defer done()
	ctx := context.Background()
	h.llm = &scriptedLLM{steps: []*Message{toolCallMsg("c-nl", "recharge", `{"amount_money":100}`)}}
	ses := &session{}
	if _, _, err := h.process(ctx, "sid-legacy-event", 42, "帮我充值100元", ses); err != nil {
		t.Fatalf("preview: %v", err)
	}
	pa := ses.PendingAction
	h.llm = &scriptedLLM{}
	if _, _, err := h.process(ctx, "sid-legacy-event", 42, "确认", ses); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	var n int64
	if err := db.Table("agent_action_events").Where("session_id = ? AND action_id = ? AND event_type = ?", "sid-legacy-event", pa.ActionID, "card.confirmed").Count(&n).Error; err != nil {
		t.Fatalf("count confirmed: %v", err)
	}
	if n != 1 {
		t.Fatalf("card.confirmed events = %d, want 1", n)
	}
}

func TestBuildMessagesDescribesMultiplePendingCards(t *testing.T) {
	first := &pendingAction{Tool: "recharge", Preview: "充值100元"}
	second := &pendingAction{Tool: commerceAddToCart, Preview: "加购一件"}
	ses := &session{PendingAction: first, PendingActions: []*pendingAction{first, second}}
	sys := buildMessages(ses, first, jevVerdict{})[0].Content
	if !strings.Contains(sys, "2 个待确认操作") || !strings.Contains(sys, "操作卡片") {
		t.Fatalf("multi-card prompt = %q", sys)
	}
	refund := &pendingAction{Tool: "refund_recharge", Preview: "退款100元"}
	sys = buildMessages(&session{PendingAction: refund}, refund, jevVerdict{})[0].Content
	if !strings.Contains(sys, "二次确认") || strings.Contains(sys, "回复「确认」或「取消」") {
		t.Fatalf("irreversible prompt = %q", sys)
	}
}
