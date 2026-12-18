package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
)

type remoteActionState struct {
	skill   string
	state   string
	summary string
	message string
}

type fakeRemoteCommerceActions struct {
	mu          sync.Mutex
	nextID      int
	previews    []string
	decisions   []a2a.ActionDecisionRequest
	buyerTokens []string
	executions  int
	actions     map[string]*remoteActionState
}

func newFakeRemoteCommerceActions() *fakeRemoteCommerceActions {
	return &fakeRemoteCommerceActions{actions: map[string]*remoteActionState{}}
}

func remoteConfirmationSchema() map[string]any {
	return map[string]any{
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
}

func fakeRemoteCommerceCard(baseURL string) a2a.AgentCard {
	return a2a.AgentCard{
		ProtocolVersion: a2a.ProtocolVersion,
		ID:              "commerce",
		Name:            "commerce",
		URL:             baseURL,
		Skills: []a2a.Skill{
			{
				ID: "commerce.add_to_cart", Name: "add_to_cart", Description: "加入购物车",
				DisplayName: "加入购物车", RunningLabel: "正在准备加入购物车",
				InputSchema: map[string]any{
					"type": "object", "additionalProperties": false,
					"required": []string{"product_id", "quantity"},
					"properties": map[string]any{
						"product_id": map[string]any{"type": "integer"},
						"quantity":   map[string]any{"type": "integer"},
					},
				},
				OutputSchema:      remoteConfirmationSchema(),
				CancelPolicy:      "cancel_before_execute",
				ConfirmationLevel: 1,
				ReplacesLocalTool: "add_to_cart",
			},
			{
				ID: "commerce.request_after_sale", Name: "request_after_sale", Description: "提交售后申请",
				DisplayName: "提交售后申请", RunningLabel: "正在准备提交售后申请",
				InputSchema: map[string]any{
					"type": "object", "additionalProperties": false,
					"required": []string{"line_id", "quantity", "reason"},
					"properties": map[string]any{
						"line_id":  map[string]any{"type": "integer"},
						"quantity": map[string]any{"type": "integer"},
						"reason":   map[string]any{"type": "string"},
					},
				},
				OutputSchema:      remoteConfirmationSchema(),
				CancelPolicy:      "cancel_before_execute",
				ConfirmationLevel: 1,
				ReplacesLocalTool: "request_after_sale",
			},
		},
	}
}

func (f *fakeRemoteCommerceActions) server(t *testing.T) *httptest.Server {
	t.Helper()
	card := fakeRemoteCommerceCard("http://subagent.test/a2a/commerce")
	handlers := map[string]a2a.SkillHandler{}
	for _, skill := range card.Skills {
		skillID := skill.ID
		handlers[skillID] = func(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
			token, _ := a2a.BuyerTokenFromContext(ctx)
			f.mu.Lock()
			defer f.mu.Unlock()
			f.buyerTokens = append(f.buyerTokens, token)
			f.nextID++
			actionID := fmt.Sprintf("act_remote_%d", f.nextID)
			summary := "将把商品 101 的数量增加 2（购物车版本 4）。"
			if skillID == "commerce.request_after_sale" {
				summary = "将为订单行 77 的数量 1 提交售后申请，原因：不想要了。这只创建申请，不会直接退款。"
			}
			args := map[string]any{"product_id": int64(101), "quantity": int64(2), "cart_version": int64(4)}
			if skillID == "commerce.request_after_sale" {
				args = map[string]any{"line_id": int64(77), "quantity": int64(1), "reason": "不想要了", "operation_id": "op-1"}
			}
			f.actions[actionID] = &remoteActionState{skill: skillID, state: actionStatusPendingConfirmation, summary: summary}
			f.previews = append(f.previews, actionID)
			data, _ := json.Marshal(map[string]any{
				"summary":            summary,
				"action_id":          actionID,
				"status":             actionStatusPendingConfirmation,
				"expires_at":         time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339),
				"cancel_policy":      cancelPolicyBeforeExecute,
				"confirmation_level": 1,
				"irreversible":       false,
				"args":               args,
			})
			return a2a.SkillResult{
				State:         a2a.TaskInputRequired,
				StatusMessage: summary,
				Artifacts: []a2a.Artifact{{
					Name: "commerce_confirmation", MIMEType: "application/json", Data: data,
				}},
			}, nil
		}
	}
	server, err := a2a.NewServer("commerce", card, a2a.NewMemoryTaskStore(), testA2AControlToken, testA2ASecret(), handlers)
	if err != nil {
		t.Fatalf("new fake commerce server: %v", err)
	}
	server.SetActionHandler(func(ctx context.Context, caller a2a.CallerContext, req a2a.ActionDecisionRequest) (a2a.ActionDecisionResult, error) {
		token, _ := a2a.BuyerTokenFromContext(ctx)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.buyerTokens = append(f.buyerTokens, token)
		f.decisions = append(f.decisions, req)
		action := f.actions[req.ActionID]
		if action == nil {
			return a2a.ActionDecisionResult{ActionID: req.ActionID, ErrorCode: a2a.ActionErrorNotFound, StatusMessage: "没有找到对应的待确认操作"}, nil
		}
		switch req.Decision {
		case "confirm":
			if action.state == actionStatusSucceeded {
				return a2a.ActionDecisionResult{ActionID: req.ActionID, State: actionStatusSucceeded, StatusMessage: action.message}, nil
			}
			if action.state != actionStatusPendingConfirmation {
				return a2a.ActionDecisionResult{ActionID: req.ActionID, State: action.state, ErrorCode: a2a.ActionErrorInvalidState, StatusMessage: "当前状态不能确认该操作"}, nil
			}
			action.state = actionStatusSucceeded
			if action.skill == "commerce.request_after_sale" {
				action.message = "已提交售后申请，申请编号 501（状态 REQUESTED）；这只创建申请，不会直接退款。"
			} else {
				action.message = "已加入购物车：商品 101 数量 2（购物车版本 4）。"
			}
			f.executions++
			return a2a.ActionDecisionResult{ActionID: req.ActionID, State: actionStatusSucceeded, StatusMessage: action.message}, nil
		case "pause":
			if action.state != actionStatusPendingConfirmation {
				return a2a.ActionDecisionResult{ActionID: req.ActionID, State: action.state, ErrorCode: a2a.ActionErrorInvalidState, StatusMessage: "当前状态不能暂停该操作"}, nil
			}
			action.state = actionStatusPaused
			return a2a.ActionDecisionResult{ActionID: req.ActionID, State: actionStatusPaused, StatusMessage: "已暂停该操作，恢复前不会执行。"}, nil
		case "resume":
			if action.state != actionStatusPaused {
				return a2a.ActionDecisionResult{ActionID: req.ActionID, State: action.state, ErrorCode: a2a.ActionErrorInvalidState, StatusMessage: "当前状态不能恢复该操作"}, nil
			}
			action.state = actionStatusPendingConfirmation
			return a2a.ActionDecisionResult{ActionID: req.ActionID, State: actionStatusPendingConfirmation, StatusMessage: "已恢复该操作，请确认后执行。"}, nil
		case "cancel":
			action.state = actionStatusCancelled
			return a2a.ActionDecisionResult{ActionID: req.ActionID, State: actionStatusCancelled, StatusMessage: "好的，已取消本次操作，没有做任何改动。"}, nil
		default:
			return a2a.ActionDecisionResult{ActionID: req.ActionID, State: action.state, ErrorCode: a2a.ActionErrorInvalidState}, nil
		}
	})
	mux := http.NewServeMux()
	mux.Handle("/a2a/commerce", server.Handler())
	mux.Handle("/a2a/commerce/", server.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func registerFakeRemoteCommerce(t *testing.T, ts *httptest.Server) *SubagentRegistry {
	t.Helper()
	registry := NewSubagentRegistry(testA2AControlToken, testA2ASecret())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := registry.Register(ctx, ts.URL+"/a2a/commerce"); err != nil {
		t.Fatalf("register fake commerce subagent: %v", err)
	}
	return registry
}

func TestSubagentCommerceWritePreviewConfirmAndActionRouting(t *testing.T) {
	h, _, token, done := newFrontendCommerceHandler(t)
	defer done()
	fake := newFakeRemoteCommerceActions()
	ts := fake.server(t)
	h.SetSubagents(true, registerFakeRemoteCommerce(t, ts))
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "subagent__commerce__commerce_add_to_cart", `{"product_id":"101","quantity":"2"}`),
	}}
	headers := map[string]string{"Authorization": "Bearer " + token}

	w, out := postFrontendChat(t, h, map[string]any{"message": "把商品101加两件到购物车"}, headers)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", w.Code, w.Body.String())
	}
	cards, _ := out["pending_actions"].([]any)
	if len(cards) != 1 {
		t.Fatalf("pending_actions = %v", out["pending_actions"])
	}
	card := cards[0].(map[string]any)
	actionID, _ := card["action_id"].(string)
	if !strings.HasPrefix(actionID, "act_remote_") || card["tool"] != "add_to_cart" ||
		card["subagent"] != "commerce" || card["status"] != actionStatusPendingConfirmation {
		t.Fatalf("card = %v", card)
	}
	if strings.Contains(w.Body.String(), token) {
		t.Fatalf("browser preview leaked buyer token: %s", w.Body.String())
	}
	fake.mu.Lock()
	if len(fake.previews) != 1 || fake.executions != 0 {
		t.Fatalf("previews=%v executions=%d", fake.previews, fake.executions)
	}
	lastBuyer := fake.buyerTokens[len(fake.buyerTokens)-1]
	fake.mu.Unlock()
	if lastBuyer != token {
		t.Fatalf("preview buyer bearer = %q, want forwarded buyer JWT", lastBuyer)
	}

	// Local write tools are replaced and the remote write skill is offered only
	// when the turn carries buyer identity.
	runtime, _ := NewCommerceRuntime(h.commerceBaseURL, token)
	ctx := WithCommerceRuntime(context.Background(), runtime)
	offered := map[string]bool{}
	for _, tool := range h.availableTools(ctx) {
		offered[tool.Function.Name] = true
	}
	if offered[commerceAddToCart] || !offered["subagent__commerce__commerce_add_to_cart"] {
		t.Fatalf("offered tools = %v, want remote write replacing local", offered)
	}

	// Confirm through the main action endpoint; the subagent executes once.
	w, out = postActionRequest(t, h, headers, map[string]any{
		"session_id": out["session_id"], "action_id": actionID, "decision": "confirm",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("confirm status=%d body=%s", w.Code, w.Body.String())
	}
	if reply, _ := out["reply"].(string); !strings.Contains(reply, "已加入购物车") {
		t.Fatalf("confirm reply = %v", out["reply"])
	}
	if out["pending_confirm"] != false || out["pending_action"] != nil {
		t.Fatalf("pending envelope after confirm = %v", out)
	}
	task, _ := out["task"].(map[string]any)
	if task == nil || task["state"] != actionStatusSucceeded {
		t.Fatalf("task = %v", task)
	}
	fake.mu.Lock()
	if fake.executions != 1 || len(fake.decisions) != 1 || fake.decisions[0].ActionID != actionID ||
		fake.decisions[0].Decision != "confirm" {
		t.Fatalf("decisions=%+v executions=%d", fake.decisions, fake.executions)
	}
	if fake.buyerTokens[len(fake.buyerTokens)-1] != token {
		t.Fatalf("confirm buyer bearer = %q, want forwarded buyer JWT", fake.buyerTokens[len(fake.buyerTokens)-1])
	}
	fake.mu.Unlock()

	// Replaying the completed card returns 404 and does not execute again.
	w, _ = postActionRequest(t, h, headers, map[string]any{
		"session_id": out["session_id"], "action_id": actionID, "decision": "confirm",
	})
	if w.Code == http.StatusOK || fake.executions != 1 {
		t.Fatalf("replay status=%d executions=%d body=%s", w.Code, fake.executions, w.Body.String())
	}
}

func TestSubagentCommerceWritePauseResumeCancelRoutesToSubagent(t *testing.T) {
	h, _, token, done := newFrontendCommerceHandler(t)
	defer done()
	fake := newFakeRemoteCommerceActions()
	ts := fake.server(t)
	h.SetSubagents(true, registerFakeRemoteCommerce(t, ts))
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "subagent__commerce__commerce_request_after_sale", `{"line_id":77,"quantity":1,"reason":"不想要了"}`),
	}}
	headers := map[string]string{"Authorization": "Bearer " + token}
	w, out := postFrontendChat(t, h, map[string]any{"message": "申请售后"}, headers)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", w.Code, w.Body.String())
	}
	cards, _ := out["pending_actions"].([]any)
	if len(cards) != 1 {
		t.Fatalf("pending_actions = %v", out["pending_actions"])
	}
	sid, _ := out["session_id"].(string)
	actionID := cards[0].(map[string]any)["action_id"].(string)

	w, out = postActionRequest(t, h, headers, map[string]any{"session_id": sid, "action_id": actionID, "decision": "pause"})
	if w.Code != http.StatusOK || !strings.Contains(out["reply"].(string), "已暂停") {
		t.Fatalf("pause status=%d body=%s", w.Code, w.Body.String())
	}
	w, out = postActionRequest(t, h, headers, map[string]any{"session_id": sid, "action_id": actionID, "decision": "resume"})
	if w.Code != http.StatusOK || !strings.Contains(out["reply"].(string), "已恢复") {
		t.Fatalf("resume status=%d body=%s", w.Code, w.Body.String())
	}
	w, out = postActionRequest(t, h, headers, map[string]any{"session_id": sid, "action_id": actionID, "decision": "cancel"})
	if w.Code != http.StatusOK || !strings.Contains(out["reply"].(string), "已取消") {
		t.Fatalf("cancel status=%d body=%s", w.Code, w.Body.String())
	}
	if out["pending_action"] != nil {
		t.Fatalf("pending_action after cancel = %v", out["pending_action"])
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.decisions) != 3 || fake.decisions[0].Decision != "pause" ||
		fake.decisions[1].Decision != "resume" || fake.decisions[2].Decision != "cancel" {
		t.Fatalf("decisions = %+v", fake.decisions)
	}
	if fake.executions != 0 {
		t.Fatalf("pause/resume/cancel executed write: executions=%d", fake.executions)
	}
	if fake.actions[actionID].state != actionStatusCancelled {
		t.Fatalf("subagent state = %q, want cancelled", fake.actions[actionID].state)
	}
}

func TestParseSubagentConfirmationRequiresCommerceExpiryAndArtifact(t *testing.T) {
	confirmation := func(name, expiresAt string) *a2a.Task {
		data, _ := json.Marshal(map[string]any{
			"summary": "预览", "action_id": "act_1", "status": actionStatusPendingConfirmation,
			"expires_at": expiresAt, "cancel_policy": cancelPolicyBeforeExecute,
			"confirmation_level": 1, "irreversible": false, "args": map[string]any{},
		})
		return &a2a.Task{
			State:     a2a.TaskInputRequired,
			Artifacts: []a2a.Artifact{{Name: name, MIMEType: "application/json", Data: data}},
		}
	}
	commerce := a2a.Skill{ReplacesLocalTool: "add_to_cart", OutputSchema: remoteConfirmationSchema()}
	billing := a2a.Skill{ReplacesLocalTool: "refund_recharge", OutputSchema: remoteConfirmationSchema()}
	expiry := time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)

	if _, _, err := parseSubagentConfirmation(commerce, confirmation("commerce_confirmation", "")); err == nil {
		t.Fatal("commerce confirmation without expiry was accepted")
	}
	if _, _, err := parseSubagentConfirmation(commerce, confirmation("billing_confirmation", expiry)); err == nil {
		t.Fatal("commerce skill accepted billing confirmation artifact")
	}
	if _, _, err := parseSubagentConfirmation(billing, confirmation("commerce_confirmation", "")); err == nil {
		t.Fatal("billing skill accepted commerce confirmation artifact")
	}
	if _, expiresAt, err := parseSubagentConfirmation(billing, confirmation("billing_confirmation", "")); err != nil || !expiresAt.IsZero() {
		t.Fatalf("billing empty expiry rejected: expires=%v err=%v", expiresAt, err)
	}
	if _, _, err := parseSubagentConfirmation(commerce, confirmation("commerce_confirmation", expiry)); err != nil {
		t.Fatalf("valid commerce confirmation rejected: %v", err)
	}
}
