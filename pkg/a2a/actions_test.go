package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClientDecideActionCallsRegisteredActionHandler(t *testing.T) {
	card := AgentCard{
		ProtocolVersion: ProtocolVersion,
		ID:              "commerce",
		Name:            "commerce",
		URL:             "http://subagent.test/a2a/commerce",
		Skills: []Skill{{
			ID:           "commerce.add_to_cart",
			InputSchema:  map[string]any{"type": "object"},
			OutputSchema: map[string]any{"type": "object"},
		}},
	}
	server, err := NewServer("commerce", card, NewMemoryTaskStore(), "control", DeriveSecret("control"), map[string]SkillHandler{
		"commerce.add_to_cart": func(context.Context, SkillRequest) (SkillResult, error) {
			return SkillResult{}, errors.New("unused")
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	var gotReq ActionDecisionRequest
	var gotCaller CallerContext
	var gotBuyer string
	server.SetActionHandler(func(ctx context.Context, caller CallerContext, req ActionDecisionRequest) (ActionDecisionResult, error) {
		gotReq = req
		gotCaller = caller
		gotBuyer, _ = BuyerTokenFromContext(ctx)
		return ActionDecisionResult{
			ActionID:      req.ActionID,
			State:         "succeeded",
			StatusMessage: "已加入购物车",
		}, nil
	})
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()
	client := NewClient(ts.URL, "control", DeriveSecret("control"), ts.Client())
	now := time.Now()
	caller := CallerContext{
		SessionID: "sid-1", SubjectID: "buyer-1", WorkspaceID: 7, Source: "browser",
		IssuedAt: now.Unix(), ExpiresAt: now.Add(5 * time.Minute).Unix(),
	}
	ctx := WithBuyerToken(context.Background(), "buyer-token")
	result, err := client.DecideAction(ctx, caller, ActionDecisionRequest{
		ActionID: "act_opaque", Decision: "confirm", AcknowledgedIrreversible: true, ConfirmationLevel: 2,
	})
	if err != nil {
		t.Fatalf("DecideAction: %v", err)
	}
	if result.ActionID != "act_opaque" || result.State != "succeeded" || result.StatusMessage != "已加入购物车" {
		t.Fatalf("result = %+v", result)
	}
	if gotReq.ActionID != "act_opaque" || gotReq.Decision != "confirm" ||
		!gotReq.AcknowledgedIrreversible || gotReq.ConfirmationLevel != 2 {
		t.Fatalf("handler request = %+v", gotReq)
	}
	if gotCaller.SubjectID != "buyer-1" || gotCaller.SessionID != "sid-1" || gotCaller.WorkspaceID != 7 {
		t.Fatalf("handler caller = %+v", gotCaller)
	}
	if gotBuyer != "buyer-token" {
		t.Fatalf("handler buyer = %q", gotBuyer)
	}
}

func TestServerRejectsInvalidActionDecisionAndMissingHandler(t *testing.T) {
	card := AgentCard{
		ProtocolVersion: ProtocolVersion,
		ID:              "commerce",
		Name:            "commerce",
		URL:             "http://subagent.test/a2a/commerce",
		Skills: []Skill{{
			ID:           "commerce.add_to_cart",
			InputSchema:  map[string]any{"type": "object"},
			OutputSchema: map[string]any{"type": "object"},
		}},
	}
	server, err := NewServer("commerce", card, NewMemoryTaskStore(), "control", DeriveSecret("control"), map[string]SkillHandler{
		"commerce.add_to_cart": func(context.Context, SkillRequest) (SkillResult, error) {
			return SkillResult{}, errors.New("unused")
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()
	client := NewClient(ts.URL, "control", DeriveSecret("control"), ts.Client())
	now := time.Now()
	caller := CallerContext{
		SessionID: "sid-1", SubjectID: "buyer-1", Source: "browser",
		IssuedAt: now.Unix(), ExpiresAt: now.Add(5 * time.Minute).Unix(),
	}
	if _, err := client.DecideAction(context.Background(), caller, ActionDecisionRequest{ActionID: "act_1", Decision: "confirm"}); err == nil {
		t.Fatal("decide without action handler succeeded")
	} else {
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != RPCMethodNotFound {
			t.Fatalf("missing handler err = %v, want RPCMethodNotFound", err)
		}
	}

	server.SetActionHandler(func(context.Context, CallerContext, ActionDecisionRequest) (ActionDecisionResult, error) {
		return ActionDecisionResult{}, errors.New("should not be called")
	})
	rawBadDecision, _ := json.Marshal(ActionDecisionRequest{ActionID: "act_1", Decision: "approve"})
	for _, raw := range [][]byte{
		rawBadDecision,
		[]byte(`{"action_id":"","decision":"confirm"}`),
		[]byte(`{"action_id":"act_1","decision":"confirm","unknown":true}`),
	} {
		reqBody, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "actions/decide",
			"params":  json.RawMessage(raw),
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL, bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(HeaderControlToken, "control")
		payload, signature, err := SignCallerContext(DeriveSecret("control"), caller)
		if err != nil {
			t.Fatalf("sign caller: %v", err)
		}
		req.Header.Set(HeaderCallerContext, payload)
		req.Header.Set(HeaderCallerSignature, signature)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("Post: %v", err)
		}
		var envelope struct {
			Error *RPCError `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&envelope)
		resp.Body.Close()
		if envelope.Error == nil || envelope.Error.Code != RPCInvalidParams {
			t.Fatalf("invalid params %s response = %+v", raw, envelope.Error)
		}
	}
}
