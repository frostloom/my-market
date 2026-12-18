package a2a

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func objectSchema(properties map[string]any, required ...string) map[string]any {
	req := make([]any, len(required))
	for i, key := range required {
		req[i] = key
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             req,
		"properties":           properties,
	}
}

func testCard() AgentCard {
	return AgentCard{
		ProtocolVersion: "1.0",
		ID:              "demo",
		Name:            "Demo Agent",
		Description:     "test agent",
		Version:         "0.1.0",
		URL:             "http://127.0.0.1/demo",
		Capabilities:    Capabilities{Streaming: true},
		Skills: []Skill{{
			ID:                "demo.echo",
			Name:              "echo",
			Description:       "echo input",
			DisplayName:       "回显",
			RunningLabel:      "正在回显",
			InputSchema:       objectSchema(map[string]any{"text": map[string]any{"type": "string", "minLength": 1}}, "text"),
			OutputSchema:      objectSchema(map[string]any{"answer": map[string]any{"type": "string"}}, "answer"),
			NeedsReasoning:    true,
			CancelPolicy:      "cancellable",
			ConfirmationLevel: 1,
			ReplacesLocalTool: "local_echo",
		}},
	}
}

func echoHandler() SkillHandler {
	return func(ctx context.Context, req SkillRequest) (SkillResult, error) {
		var input struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(req.Input, &input); err != nil {
			return SkillResult{}, err
		}
		out, err := json.Marshal(map[string]string{"answer": "echo:" + input.Text})
		if err != nil {
			return SkillResult{}, err
		}
		return SkillResult{
			Artifacts: []Artifact{{Name: "echo", MIMEType: "application/json", Data: out}},
		}, nil
	}
}

type testEnv struct {
	server  *Server
	httpURL string
	store   *MemoryTaskStore
	token   string
	secret  []byte
}

func newTestEnv(t *testing.T, handlers map[string]SkillHandler) *testEnv {
	t.Helper()
	store := NewMemoryTaskStore()
	secret := DeriveSecret("control-token")
	if handlers == nil {
		handlers = map[string]SkillHandler{"demo.echo": echoHandler()}
	}
	srv, err := NewServer("demo", testCard(), store, "control-token", secret, handlers)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &testEnv{server: srv, httpURL: ts.URL, store: store, token: "control-token", secret: secret}
}

func testCaller(session string, workspace uint64) CallerContext {
	now := time.Now()
	return CallerContext{
		SessionID:   session,
		SubjectID:   "user-1",
		WorkspaceID: workspace,
		Source:      "browser",
		Roles:       []string{"user"},
		TraceID:     "trace-1",
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(5 * time.Minute).Unix(),
	}
}

type rpcTestResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *RPCError       `json:"error"`
}

func doRPCWithHeaders(t *testing.T, url string, headers map[string]string, body string) (int, rpcTestResponse) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post rpc: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var parsed rpcTestResponse
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("decode response %q: %v", raw, err)
		}
	}
	return resp.StatusCode, parsed
}

func rpcHeaders(token string, caller *CallerContext, secret []byte) map[string]string {
	headers := map[string]string{}
	if token != "" {
		headers[HeaderControlToken] = token
	}
	if caller != nil {
		payload, sig, err := SignCallerContext(secret, *caller)
		if err != nil {
			panic(err)
		}
		headers[HeaderCallerContext] = payload
		headers[HeaderCallerSignature] = sig
	}
	return headers
}

func doRPC(t *testing.T, url, token string, caller *CallerContext, secret []byte, body string) (int, rpcTestResponse) {
	t.Helper()
	return doRPCWithHeaders(t, url, rpcHeaders(token, caller, secret), body)
}

func rpcBody(t *testing.T, method string, params any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		t.Fatalf("marshal rpc body: %v", err)
	}
	return string(raw)
}

func mutateHex(s string) string {
	if s == "" {
		return "00"
	}
	b := []byte(s)
	if b[0] == 'a' {
		b[0] = 'b'
	} else {
		b[0] = 'a'
	}
	return string(b)
}

func getCard(t *testing.T, url, token string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new card request: %v", err)
	}
	if token != "" {
		req.Header.Set(HeaderControlToken, token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get card: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read card body: %v", err)
	}
	return resp.StatusCode, body
}

func TestValidateCardRejectsMissingSkillsAndBadSchema(t *testing.T) {
	if err := ValidateCard(testCard()); err != nil {
		t.Fatalf("valid card rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*AgentCard)
	}{
		{"missing skills", func(c *AgentCard) { c.Skills = nil }},
		{"missing skill id", func(c *AgentCard) { c.Skills[0].ID = "" }},
		{"nil input schema", func(c *AgentCard) { c.Skills[0].InputSchema = nil }},
		{"empty output schema", func(c *AgentCard) { c.Skills[0].OutputSchema = map[string]any{} }},
		{"bad schema type", func(c *AgentCard) {
			c.Skills[0].InputSchema = map[string]any{
				"type":       "object",
				"properties": map[string]any{"text": map[string]any{"type": "not-a-type"}},
			}
		}},
		{"unsupported schema keyword", func(c *AgentCard) {
			c.Skills[0].OutputSchema = map[string]any{
				"type":       "object",
				"properties": map[string]any{"answer": map[string]any{"type": "string", "pattern": "x"}},
			}
		}},
		{"wrong protocol version", func(c *AgentCard) { c.ProtocolVersion = "2.0" }},
		{"missing id", func(c *AgentCard) { c.ID = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			card := testCard()
			tc.mutate(&card)
			if err := ValidateCard(card); err == nil {
				t.Fatal("expected ValidateCard error")
			}
		})
	}
}

func TestValidateObjectEnforcesRequiredUnknownFieldsAndTypes(t *testing.T) {
	schema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []any{"query", "count"},
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "minLength": 1, "maxLength": 4},
			"count": map[string]any{"type": "integer"},
			"mode":  map[string]any{"type": "string", "enum": []any{"fast", "slow"}},
			"tags":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"nested": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []any{"ok"},
				"properties":           map[string]any{"ok": map[string]any{"type": "boolean"}},
			},
		},
	}

	valid := `{"query":"你好","count":2,"mode":"fast","tags":["a","b"],"nested":{"ok":true}}`
	if err := ValidateObject(schema, json.RawMessage(valid)); err != nil {
		t.Fatalf("valid object rejected: %v", err)
	}
	if err := ValidateObject(schema, json.RawMessage(`{"query":"你好世界","count":1}`)); err != nil {
		t.Fatalf("4-rune query rejected: %v", err)
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"missing required", `{"query":"ok"}`},
		{"unknown field", `{"query":"ok","count":1,"messages":[]}`},
		{"wrong string type", `{"query":5,"count":1}`},
		{"missing field still unknown", `{"query":"ok","count":1,"extra":true}`},
		{"too short rune length", `{"query":"","count":1}`},
		{"too long rune length", `{"query":"你好世界啊","count":1}`},
		{"non-integer", `{"query":"ok","count":1.5}`},
		{"enum violation", `{"query":"ok","count":1,"mode":"other"}`},
		{"array item type", `{"query":"ok","count":1,"tags":[1]}`},
		{"nested field type", `{"query":"ok","count":1,"nested":{"ok":"yes"}}`},
		{"nested unknown field", `{"query":"ok","count":1,"nested":{"ok":true,"bad":1}}`},
		{"not an object", `["query"]`},
		{"invalid json", `{"query":`},
		{"trailing json", `{"query":"ok","count":1} {"extra":1}`},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateObject(schema, json.RawMessage(tc.raw)); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}

	unsupported := map[string]any{"type": "string", "pattern": "^a$"}
	if err := ValidateObject(unsupported, json.RawMessage(`"abc"`)); err == nil {
		t.Fatal("expected unsupported keyword to fail closed")
	}
	if err := ValidateObject(nil, json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected nil schema to fail closed")
	}
}

func TestCallerContextSignVerifyAndExpiry(t *testing.T) {
	secret := DeriveSecret("control-token")
	if len(secret) == 0 {
		t.Fatal("derived secret is empty")
	}
	if !bytes.Equal(secret, DeriveSecret("control-token")) {
		t.Fatal("DeriveSecret is not deterministic")
	}
	if bytes.Equal(secret, DeriveSecret("other-token")) {
		t.Fatal("DeriveSecret ignores the control token")
	}

	now := time.Now()
	caller := CallerContext{
		SessionID:   "sess-1",
		SubjectID:   "user-1",
		WorkspaceID: 42,
		Source:      "browser",
		Roles:       []string{"user", "admin"},
		TraceID:     "trace-1",
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(5 * time.Minute).Unix(),
	}
	payload, sig, err := SignCallerContext(secret, caller)
	if err != nil {
		t.Fatalf("SignCallerContext: %v", err)
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		t.Fatalf("payload is not base64url: %v", err)
	}
	if _, err := hex.DecodeString(sig); err != nil || len(sig) != 64 {
		t.Fatalf("signature is not a sha256 hex digest: %q", sig)
	}
	var fields map[string]any
	if err := json.Unmarshal(rawPayload, &fields); err != nil {
		t.Fatalf("payload is not JSON: %v", err)
	}
	for _, key := range []string{"session_id", "subject_id", "workspace_id", "source", "roles", "trace_id", "issued_at", "expires_at"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("payload missing snake_case field %q", key)
		}
	}

	got, err := VerifyCallerContext(secret, payload, sig, now)
	if err != nil {
		t.Fatalf("VerifyCallerContext: %v", err)
	}
	if !reflect.DeepEqual(got, caller) {
		t.Fatalf("verified context = %+v, want %+v", got, caller)
	}

	tamperedCaller := caller
	tamperedCaller.SessionID = "other-session"
	tamperedPayload, _, err := SignCallerContext(secret, tamperedCaller)
	if err != nil {
		t.Fatalf("sign tampered caller: %v", err)
	}
	if _, err := VerifyCallerContext(secret, tamperedPayload, sig, now); err == nil {
		t.Fatal("expected tampered payload rejection")
	}
	if _, err := VerifyCallerContext(secret, payload, mutateHex(sig), now); err == nil {
		t.Fatal("expected tampered signature rejection")
	}
	if _, err := VerifyCallerContext(secret, payload, "not-hex", now); err == nil {
		t.Fatal("expected malformed signature rejection")
	}
	if _, err := VerifyCallerContext(DeriveSecret("other-token"), payload, sig, now); err == nil {
		t.Fatal("expected wrong secret rejection")
	}
	if _, err := VerifyCallerContext(secret, payload, sig, now.Add(6*time.Minute)); err == nil {
		t.Fatal("expected expired context rejection")
	}
	future := caller
	future.IssuedAt = now.Add(5 * time.Minute).Unix()
	future.ExpiresAt = now.Add(10 * time.Minute).Unix()
	if futurePayload, futureSig, err := SignCallerContext(secret, future); err != nil {
		t.Fatalf("sign future caller: %v", err)
	} else if _, err := VerifyCallerContext(secret, futurePayload, futureSig, now); err == nil {
		t.Fatal("expected future issued context rejection")
	}
	longLived := caller
	longLived.IssuedAt = now.Unix()
	longLived.ExpiresAt = now.Add(30 * time.Minute).Unix()
	if longPayload, longSig, err := SignCallerContext(secret, longLived); err != nil {
		t.Fatalf("sign long-lived caller: %v", err)
	} else if _, err := VerifyCallerContext(secret, longPayload, longSig, now); err == nil {
		t.Fatal("expected over-lifetime context rejection")
	}
	if _, _, err := SignCallerContext(nil, caller); err == nil {
		t.Fatal("expected empty secret rejection")
	}
}

func TestNewServerValidatesCardAndAgentID(t *testing.T) {
	store := NewMemoryTaskStore()
	handlers := map[string]SkillHandler{"demo.echo": echoHandler()}
	if _, err := NewServer("other", testCard(), store, "control-token", nil, handlers); err == nil {
		t.Fatal("expected mismatched agent id rejection")
	}
	bad := testCard()
	bad.Skills = nil
	if _, err := NewServer("demo", bad, store, "control-token", nil, handlers); err == nil {
		t.Fatal("expected invalid card rejection")
	}
}

func TestServerAuthRejectsMissingTokenAndTamperedContext(t *testing.T) {
	env := newTestEnv(t, nil)
	caller := testCaller("sess-auth", 1)
	body := rpcBody(t, "tasks/get", GetTaskParams{TaskID: "task_missing"})

	payload, sig, err := SignCallerContext(env.secret, caller)
	if err != nil {
		t.Fatalf("sign caller: %v", err)
	}
	otherCaller := caller
	otherCaller.SessionID = "sess-other"
	otherPayload, _, err := SignCallerContext(env.secret, otherCaller)
	if err != nil {
		t.Fatalf("sign other caller: %v", err)
	}
	expired := caller
	expired.IssuedAt = time.Now().Add(-10 * time.Minute).Unix()
	expired.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	expiredPayload, expiredSig, err := SignCallerContext(env.secret, expired)
	if err != nil {
		t.Fatalf("sign expired caller: %v", err)
	}

	cases := []struct {
		name    string
		headers map[string]string
	}{
		{"missing token", map[string]string{
			HeaderCallerContext:   payload,
			HeaderCallerSignature: sig,
		}},
		{"wrong token", map[string]string{
			HeaderControlToken:    "wrong",
			HeaderCallerContext:   payload,
			HeaderCallerSignature: sig,
		}},
		{"missing caller context", map[string]string{
			HeaderControlToken: env.token,
		}},
		{"tampered signature", map[string]string{
			HeaderControlToken:    env.token,
			HeaderCallerContext:   payload,
			HeaderCallerSignature: mutateHex(sig),
		}},
		{"tampered payload", map[string]string{
			HeaderControlToken:    env.token,
			HeaderCallerContext:   otherPayload,
			HeaderCallerSignature: sig,
		}},
		{"expired context", map[string]string{
			HeaderControlToken:    env.token,
			HeaderCallerContext:   expiredPayload,
			HeaderCallerSignature: expiredSig,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, resp := doRPCWithHeaders(t, env.httpURL, tc.headers, body)
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}
			if resp.Error == nil {
				t.Fatal("expected rpc error")
			}
			if resp.Error.Code != RPCUnauthorized {
				t.Fatalf("error code = %d, want %d", resp.Error.Code, RPCUnauthorized)
			}
		})
	}
}

func TestServerMessageSendGetCancelAndEvents(t *testing.T) {
	env := newTestEnv(t, nil)
	caller := testCaller("sess-1", 42)
	cardURL := env.httpURL + "/.well-known/agent-card.json"

	if status, _ := getCard(t, cardURL, ""); status != http.StatusUnauthorized {
		t.Fatalf("card GET without token status = %d, want 401", status)
	}
	status, cardRaw := getCard(t, cardURL, env.token)
	if status != http.StatusOK {
		t.Fatalf("card GET with token status = %d, want 200", status)
	}
	var fetched AgentCard
	if err := json.Unmarshal(cardRaw, &fetched); err != nil {
		t.Fatalf("decode card: %v", err)
	}
	if err := ValidateCard(fetched); err != nil {
		t.Fatalf("fetched card invalid: %v", err)
	}
	if fetched.ID != "demo" || fetched.ProtocolVersion != "1.0" {
		t.Fatalf("fetched card = %+v", fetched)
	}
	var cardMap map[string]any
	if err := json.Unmarshal(cardRaw, &cardMap); err != nil {
		t.Fatalf("decode card map: %v", err)
	}
	skills, _ := cardMap["skills"].([]any)
	if len(skills) != 1 {
		t.Fatalf("card skills = %v", cardMap["skills"])
	}
	skillMap, _ := skills[0].(map[string]any)
	for _, key := range []string{"display_name", "running_label", "input_schema", "output_schema", "needs_reasoning", "cancel_policy", "confirmation_level", "replaces_local_tool"} {
		if _, ok := skillMap[key]; !ok {
			t.Fatalf("skill JSON missing %q: %v", key, skillMap)
		}
	}

	sendBody := rpcBody(t, "message/send", SendMessageParams{
		AgentID: "demo",
		Skill:   "demo.echo",
		Message: Message{
			Role:      "user",
			ContextID: "ctx-1",
			Parts:     []Part{{Type: "data", Data: json.RawMessage(`{"text":"hello"}`)}},
		},
	})
	status, sendResp := doRPC(t, env.httpURL, env.token, &caller, env.secret, sendBody)
	if status != http.StatusOK {
		t.Fatalf("message/send status = %d, want 200", status)
	}
	if sendResp.Error != nil {
		t.Fatalf("message/send rpc error: %+v", sendResp.Error)
	}
	var task Task
	if err := json.Unmarshal(sendResp.Result, &task); err != nil {
		t.Fatalf("decode task: %v", err)
	}
	if task.State != TaskCompleted {
		t.Fatalf("task state = %q, want %q", task.State, TaskCompleted)
	}
	if !strings.HasPrefix(task.ID, "task_") || len(task.ID) != len("task_")+16 {
		t.Fatalf("task id = %q, want task_ + 16 hex", task.ID)
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(task.ID, "task_")); err != nil {
		t.Fatalf("task id suffix is not hex: %v", err)
	}
	if task.AgentID != "demo" || task.Skill != "demo.echo" || task.ContextID != "ctx-1" {
		t.Fatalf("task metadata = %+v", task)
	}
	if len(task.Artifacts) != 1 || task.Artifacts[0].Name != "echo" || task.Artifacts[0].MIMEType != "application/json" {
		t.Fatalf("task artifacts = %+v", task.Artifacts)
	}
	var artifactData map[string]any
	if err := json.Unmarshal(task.Artifacts[0].Data, &artifactData); err != nil {
		t.Fatalf("artifact data invalid JSON: %v", err)
	}
	if artifactData["answer"] != "echo:hello" {
		t.Fatalf("artifact answer = %v", artifactData["answer"])
	}
	if task.CreatedAt.IsZero() || task.UpdatedAt.IsZero() {
		t.Fatalf("task timestamps are zero: %+v", task)
	}

	status, getResp := doRPC(t, env.httpURL, env.token, &caller, env.secret, rpcBody(t, "tasks/get", GetTaskParams{TaskID: task.ID}))
	if status != http.StatusOK || getResp.Error != nil {
		t.Fatalf("tasks/get failed: status=%d err=%+v", status, getResp.Error)
	}
	var fetchedTask Task
	if err := json.Unmarshal(getResp.Result, &fetchedTask); err != nil {
		t.Fatalf("decode fetched task: %v", err)
	}
	if fetchedTask.ID != task.ID || fetchedTask.State != TaskCompleted || len(fetchedTask.Artifacts) != 1 {
		t.Fatalf("fetched task = %+v, want id %q completed", fetchedTask, task.ID)
	}

	_, cancelResp := doRPC(t, env.httpURL, env.token, &caller, env.secret, rpcBody(t, "tasks/cancel", CancelTaskParams{TaskID: task.ID}))
	if cancelResp.Error == nil || cancelResp.Error.Code != RPCTaskNotCancelable {
		t.Fatalf("tasks/cancel error = %+v, want code %d", cancelResp.Error, RPCTaskNotCancelable)
	}

	events := env.store.Events()
	byType := map[string]Event{}
	for _, ev := range events {
		byType[ev.Type] = ev
	}
	created, ok := byType["task.created"]
	if !ok {
		t.Fatalf("missing task.created event: %+v", events)
	}
	if created.SessionID != caller.SessionID || created.WorkspaceID != caller.WorkspaceID ||
		created.ActorSubjectID != caller.SubjectID || created.TaskID != task.ID ||
		created.AgentID != "demo" || created.Skill != "demo.echo" || created.State != string(TaskSubmitted) {
		t.Fatalf("task.created event = %+v", created)
	}
	if !strings.Contains(string(created.Detail), "hello") {
		t.Fatalf("task.created detail = %s, want input", created.Detail)
	}
	completed, ok := byType["task.completed"]
	if !ok {
		t.Fatalf("missing task.completed event: %+v", events)
	}
	if completed.TaskID != task.ID || completed.State != string(TaskCompleted) {
		t.Fatalf("task.completed event = %+v", completed)
	}

	for _, tc := range []struct {
		name   string
		caller CallerContext
	}{
		{"cross session", testCaller("sess-2", 42)},
		{"cross workspace", testCaller("sess-1", 43)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, resp := doRPC(t, env.httpURL, env.token, &tc.caller, env.secret, rpcBody(t, "tasks/get", GetTaskParams{TaskID: task.ID}))
			if resp.Error == nil || resp.Error.Code != RPCTaskNotFound {
				t.Fatalf("tasks/get error = %+v, want code %d", resp.Error, RPCTaskNotFound)
			}
		})
	}

	if _, resp := doRPC(t, env.httpURL, "", &caller, env.secret, rpcBody(t, "tasks/get", GetTaskParams{TaskID: task.ID})); resp.Error == nil || resp.Error.Code != RPCUnauthorized {
		t.Fatalf("missing token error = %+v, want code %d", resp.Error, RPCUnauthorized)
	}
	headers := rpcHeaders(env.token, &caller, env.secret)
	headers[HeaderCallerSignature] = mutateHex(headers[HeaderCallerSignature])
	if _, resp := doRPCWithHeaders(t, env.httpURL, headers, rpcBody(t, "tasks/get", GetTaskParams{TaskID: task.ID})); resp.Error == nil || resp.Error.Code != RPCUnauthorized {
		t.Fatalf("bad signature error = %+v, want code %d", resp.Error, RPCUnauthorized)
	}
}

func TestServerValidationFailuresAndCancelLifecycle(t *testing.T) {
	caller := testCaller("sess-fail", 9)

	t.Run("unknown method and invalid request", func(t *testing.T) {
		env := newTestEnv(t, nil)
		if _, resp := doRPC(t, env.httpURL, env.token, &caller, env.secret, rpcBody(t, "tasks/list", map[string]any{})); resp.Error == nil || resp.Error.Code != RPCMethodNotFound {
			t.Fatalf("unknown method error = %+v", resp.Error)
		}
		headers := rpcHeaders(env.token, &caller, env.secret)
		if _, resp := doRPCWithHeaders(t, env.httpURL, headers, `{not-json`); resp.Error == nil || resp.Error.Code != RPCInvalidRequest {
			t.Fatalf("invalid request error = %+v", resp.Error)
		}
	})

	t.Run("invalid params", func(t *testing.T) {
		env := newTestEnv(t, nil)
		bodies := map[string]string{
			"unknown skill": rpcBody(t, "message/send", SendMessageParams{
				Skill:   "demo.missing",
				Message: MessageRPCData(`{"text":"hello"}`),
			}),
			"missing data part": rpcBody(t, "message/send", SendMessageParams{
				Skill:   "demo.echo",
				Message: Message{Role: "user", Parts: []Part{{Type: "text", Text: "hello"}}},
			}),
			"schema violation": rpcBody(t, "message/send", SendMessageParams{
				Skill:   "demo.echo",
				Message: MessageRPCData(`{"text":""}`),
			}),
			"missing task id": rpcBody(t, "tasks/get", GetTaskParams{}),
		}
		for name, body := range bodies {
			t.Run(name, func(t *testing.T) {
				_, resp := doRPC(t, env.httpURL, env.token, &caller, env.secret, body)
				if resp.Error == nil || resp.Error.Code != RPCInvalidParams {
					t.Fatalf("error = %+v, want code %d", resp.Error, RPCInvalidParams)
				}
			})
		}
	})

	t.Run("handler error records failed task", func(t *testing.T) {
		env := newTestEnv(t, map[string]SkillHandler{
			"demo.echo": func(ctx context.Context, req SkillRequest) (SkillResult, error) {
				return SkillResult{}, errors.New("boom")
			},
		})
		_, resp := doRPC(t, env.httpURL, env.token, &caller, env.secret, rpcBody(t, "message/send", SendMessageParams{
			Skill:   "demo.echo",
			Message: MessageRPCData(`{"text":"hello"}`),
		}))
		if resp.Error != nil {
			t.Fatalf("unexpected rpc error: %+v", resp.Error)
		}
		var task Task
		if err := json.Unmarshal(resp.Result, &task); err != nil {
			t.Fatalf("decode task: %v", err)
		}
		if task.State != TaskFailed || task.Error == nil || task.Error.Code != "skill_failed" || task.Error.Message != "boom" {
			t.Fatalf("failed task = %+v", task)
		}
		if !hasEvent(env.store.Events(), "task.failed", task.ID) {
			t.Fatalf("missing task.failed event: %+v", env.store.Events())
		}
	})

	t.Run("invalid output records failed task", func(t *testing.T) {
		env := newTestEnv(t, map[string]SkillHandler{
			"demo.echo": func(ctx context.Context, req SkillRequest) (SkillResult, error) {
				return SkillResult{Artifacts: []Artifact{{Name: "echo", MIMEType: "application/json", Data: json.RawMessage(`{"wrong":1}`)}}}, nil
			},
		})
		_, resp := doRPC(t, env.httpURL, env.token, &caller, env.secret, rpcBody(t, "message/send", SendMessageParams{
			Skill:   "demo.echo",
			Message: MessageRPCData(`{"text":"hello"}`),
		}))
		if resp.Error != nil {
			t.Fatalf("unexpected rpc error: %+v", resp.Error)
		}
		var task Task
		if err := json.Unmarshal(resp.Result, &task); err != nil {
			t.Fatalf("decode task: %v", err)
		}
		if task.State != TaskFailed || task.Error == nil || task.Error.Code != "invalid_output" {
			t.Fatalf("invalid output task = %+v", task)
		}
		if !hasEvent(env.store.Events(), "task.failed", task.ID) {
			t.Fatalf("missing task.failed event: %+v", env.store.Events())
		}
	})

	t.Run("cancel submitted task then terminal", func(t *testing.T) {
		env := newTestEnv(t, nil)
		cancelCaller := testCaller("sess-cancel", 9)
		seed := Task{
			ID:        "task_seed",
			AgentID:   "demo",
			Skill:     "demo.echo",
			State:     TaskSubmitted,
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		}
		meta := TaskMeta{SessionID: cancelCaller.SessionID, WorkspaceID: cancelCaller.WorkspaceID, ActorSubjectID: cancelCaller.SubjectID, Source: cancelCaller.Source}
		if err := env.store.SaveTask(context.Background(), seed, meta); err != nil {
			t.Fatalf("save seed task: %v", err)
		}
		_, resp := doRPC(t, env.httpURL, env.token, &cancelCaller, env.secret, rpcBody(t, "tasks/cancel", CancelTaskParams{TaskID: seed.ID}))
		if resp.Error != nil {
			t.Fatalf("cancel rpc error: %+v", resp.Error)
		}
		var canceled Task
		if err := json.Unmarshal(resp.Result, &canceled); err != nil {
			t.Fatalf("decode canceled task: %v", err)
		}
		if canceled.State != TaskCanceled {
			t.Fatalf("canceled state = %q, want %q", canceled.State, TaskCanceled)
		}
		if !hasEvent(env.store.Events(), "task.canceled", seed.ID) {
			t.Fatalf("missing task.canceled event: %+v", env.store.Events())
		}
		_, again := doRPC(t, env.httpURL, env.token, &cancelCaller, env.secret, rpcBody(t, "tasks/cancel", CancelTaskParams{TaskID: seed.ID}))
		if again.Error == nil || again.Error.Code != RPCTaskNotCancelable {
			t.Fatalf("second cancel error = %+v", again.Error)
		}
	})
}

func TestServerRejectsUnknownFieldsAndTrailingJSON(t *testing.T) {
	env := newTestEnv(t, nil)
	caller := testCaller("sess-strict", 1)
	cases := []struct {
		name     string
		body     string
		wantCode int
	}{
		{"request unknown field", `{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"task_id":"task_missing"},"extra":true}`, RPCInvalidRequest},
		{"request trailing json", `{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"task_id":"task_missing"}}{"extra":1}`, RPCInvalidRequest},
		{"params unknown field", `{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"task_id":"task_missing","history":[]}}`, RPCInvalidParams},
		{"params trailing json", `{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"task_id":"task_missing"}}{"task_id":"other"}`, RPCInvalidRequest},
		{"send params unknown field", `{"jsonrpc":"2.0","id":1,"method":"message/send","params":{"agent_id":"demo","skill":"demo.echo","message":{"role":"user","parts":[{"type":"data","data":{"text":"hi"}}]},"messages":[]}}`, RPCInvalidParams},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, resp := doRPC(t, env.httpURL, env.token, &caller, env.secret, tc.body)
			if resp.Error == nil || resp.Error.Code != tc.wantCode {
				t.Fatalf("error = %+v, want code %d", resp.Error, tc.wantCode)
			}
		})
	}
	var params GetTaskParams
	if err := decodeParams(json.RawMessage(`{"task_id":"task_missing"}{"task_id":"other"}`), &params); err == nil {
		t.Fatal("decodeParams accepted trailing JSON")
	}
	if err := decodeParams(json.RawMessage(`{"task_id":"task_missing","extra":true}`), &params); err == nil {
		t.Fatal("decodeParams accepted unknown field")
	}
}

func signRawCallerPayload(secret, raw []byte) (string, string) {
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(payload))
	return payload, hex.EncodeToString(mac.Sum(nil))
}

func TestCallerContextRejectsUnknownFieldsAndTrailingJSON(t *testing.T) {
	secret := DeriveSecret("control-token")
	now := time.Now()
	caller := testCaller("sess-strict-context", 1)
	valid, err := json.Marshal(caller)
	if err != nil {
		t.Fatalf("marshal caller: %v", err)
	}
	var callerMap map[string]any
	if err := json.Unmarshal(valid, &callerMap); err != nil {
		t.Fatalf("unmarshal caller map: %v", err)
	}
	callerMap["extra"] = true
	withUnknown, err := json.Marshal(callerMap)
	if err != nil {
		t.Fatalf("marshal unknown caller: %v", err)
	}
	withTrailing := append(append([]byte(nil), valid...), []byte(`{"extra":1}`)...)
	for name, raw := range map[string][]byte{
		"unknown field": withUnknown,
		"trailing json": withTrailing,
	} {
		t.Run(name, func(t *testing.T) {
			payload, sig := signRawCallerPayload(secret, raw)
			if _, err := VerifyCallerContext(secret, payload, sig, now); err == nil {
				t.Fatal("accepted non-canonical caller context payload")
			}
		})
	}
	payload, sig := signRawCallerPayload(secret, valid)
	if _, err := VerifyCallerContext(secret, payload, sig, now); err != nil {
		t.Fatalf("valid caller context rejected: %v", err)
	}
}

func TestServerRejectsInvalidStateAndMissingCompletedArtifacts(t *testing.T) {
	caller := testCaller("sess-invalid-state", 3)
	cases := []struct {
		name    string
		result  SkillResult
		wantMsg string
	}{
		{"invalid state", SkillResult{State: TaskState("bogus")}, `invalid task state "bogus"`},
		{"completed without artifacts", SkillResult{State: TaskCompleted}, "completed task requires at least one artifact"},
		{"default completed without artifacts", SkillResult{}, "completed task requires at least one artifact"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, map[string]SkillHandler{
				"demo.echo": func(ctx context.Context, req SkillRequest) (SkillResult, error) {
					return tc.result, nil
				},
			})
			_, resp := doRPC(t, env.httpURL, env.token, &caller, env.secret, rpcBody(t, "message/send", SendMessageParams{
				Skill:   "demo.echo",
				Message: MessageRPCData(`{"text":"hello"}`),
			}))
			if resp.Error != nil {
				t.Fatalf("unexpected rpc error: %+v", resp.Error)
			}
			var task Task
			if err := json.Unmarshal(resp.Result, &task); err != nil {
				t.Fatalf("decode task: %v", err)
			}
			if task.State != TaskFailed || task.Error == nil || task.Error.Code != "invalid_output" || !strings.Contains(task.Error.Message, tc.wantMsg) {
				t.Fatalf("task = %+v, want failed invalid_output containing %q", task, tc.wantMsg)
			}
			if hasEvent(env.store.Events(), "task.completed", task.ID) {
				t.Fatalf("invalid result recorded task.completed: %+v", env.store.Events())
			}
			if !hasEvent(env.store.Events(), "task.failed", task.ID) {
				t.Fatalf("missing task.failed event: %+v", env.store.Events())
			}
		})
	}
}

func MessageRPCData(data string) Message {
	return Message{Role: "user", Parts: []Part{{Type: "data", Data: json.RawMessage(data)}}}
}

func hasEvent(events []Event, eventType, taskID string) bool {
	for _, ev := range events {
		if ev.Type == eventType && ev.TaskID == taskID {
			return true
		}
	}
	return false
}

func TestServerPersistsTerminalStateAfterRequestCancel(t *testing.T) {
	secret := DeriveSecret("control-token")
	caller := testCaller("sess-cancel-persist", 1)
	params, err := json.Marshal(SendMessageParams{
		AgentID: "demo",
		Skill:   "demo.echo",
		Message: MessageRPCData(`{"text":"hello"}`),
	})
	if err != nil {
		t.Fatalf("marshal send params: %v", err)
	}

	run := func(t *testing.T, handler func(context.Context, context.CancelFunc) (SkillResult, error), wantState TaskState, wantEvent string) {
		t.Helper()
		store := &ctxCheckingStore{MemoryTaskStore: NewMemoryTaskStore()}
		var cancel context.CancelFunc
		srv, err := NewServer("demo", testCard(), store, "control-token", secret, map[string]SkillHandler{
			"demo.echo": func(ctx context.Context, req SkillRequest) (SkillResult, error) {
				return handler(ctx, cancel)
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		ctx, cancelFn := context.WithCancel(context.Background())
		cancel = cancelFn
		result, rpcErr := srv.handleSendMessage(ctx, caller, params)
		if rpcErr != nil {
			t.Fatalf("handleSendMessage error = %+v", rpcErr)
		}
		task, ok := result.(Task)
		if !ok || task.State != wantState {
			t.Fatalf("task = %#v, want state %q", result, wantState)
		}
		saved, _, err := store.MemoryTaskStore.GetTask(context.Background(), task.ID)
		if err != nil {
			t.Fatalf("saved task lookup: %v", err)
		}
		if saved.State != wantState {
			t.Fatalf("saved state = %q, want %q", saved.State, wantState)
		}
		if !hasEvent(store.Events(), wantEvent, task.ID) {
			t.Fatalf("missing %s event after canceled request: %+v", wantEvent, store.Events())
		}
	}

	t.Run("failure", func(t *testing.T) {
		run(t, func(ctx context.Context, cancel context.CancelFunc) (SkillResult, error) {
			cancel()
			return SkillResult{}, ctx.Err()
		}, TaskFailed, "task.failed")
	})
	t.Run("completion", func(t *testing.T) {
		run(t, func(ctx context.Context, cancel context.CancelFunc) (SkillResult, error) {
			cancel()
			return SkillResult{Artifacts: []Artifact{{Name: "echo", MIMEType: "application/json", Data: json.RawMessage(`{"answer":"ok"}`)}}}, nil
		}, TaskCompleted, "task.completed")
	})
}

// ctxCheckingStore rejects task writes made with a canceled request context,
// matching real database drivers after a client disconnects.
type ctxCheckingStore struct {
	*MemoryTaskStore
}

func (s *ctxCheckingStore) SaveTask(ctx context.Context, task Task, meta TaskMeta) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MemoryTaskStore.SaveTask(ctx, task, meta)
}

func (s *ctxCheckingStore) AppendEvent(ctx context.Context, event Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MemoryTaskStore.AppendEvent(ctx, event)
}

func TestServerHandlerPanicRecordsFailedTask(t *testing.T) {
	secret := DeriveSecret("control-token")
	store := NewMemoryTaskStore()
	srv, err := NewServer("demo", testCard(), store, "control-token", secret, map[string]SkillHandler{
		"demo.echo": func(context.Context, SkillRequest) (SkillResult, error) {
			panic("boom")
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	params, err := json.Marshal(SendMessageParams{
		AgentID: "demo",
		Skill:   "demo.echo",
		Message: MessageRPCData(`{"text":"hello"}`),
	})
	if err != nil {
		t.Fatalf("marshal send params: %v", err)
	}
	result, rpcErr := srv.handleSendMessage(context.Background(), testCaller("sess-panic", 1), params)
	if rpcErr != nil {
		t.Fatalf("handleSendMessage error = %+v", rpcErr)
	}
	task, ok := result.(Task)
	if !ok || task.State != TaskFailed || task.Error == nil || !strings.Contains(task.Error.Message, "panic") {
		t.Fatalf("panic task = %#v", result)
	}
	if !hasEvent(store.Events(), "task.failed", task.ID) {
		t.Fatalf("missing task.failed event after panic: %+v", store.Events())
	}
}

func TestServerRejectsOversizedRequestBody(t *testing.T) {
	env := newTestEnv(t, nil)
	caller := testCaller("sess-large", 1)
	body := `{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"task_id":"` + strings.Repeat("x", maxRequestBodyBytes) + `"}}`
	_, resp := doRPC(t, env.httpURL, env.token, &caller, env.secret, body)
	if resp.Error == nil || resp.Error.Code != RPCInvalidRequest {
		t.Fatalf("oversized body error = %+v, want code %d", resp.Error, RPCInvalidRequest)
	}
}

func TestClientRoundTripAndCardFetch(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()
	httpClient := &http.Client{Timeout: 5 * time.Second}

	card, err := FetchCard(ctx, httpClient, env.httpURL, env.token)
	if err != nil {
		t.Fatalf("FetchCard: %v", err)
	}
	if err := ValidateCard(card); err != nil {
		t.Fatalf("fetched card invalid: %v", err)
	}
	if card.ID != "demo" || card.ProtocolVersion != "1.0" || len(card.Skills) != 1 {
		t.Fatalf("card = %+v", card)
	}
	if card.Skills[0].ID != "demo.echo" || card.Skills[0].DisplayName != "回显" || card.Skills[0].ReplacesLocalTool != "local_echo" {
		t.Fatalf("skill = %+v", card.Skills[0])
	}
	if _, err := FetchCard(ctx, httpClient, env.httpURL, "wrong-token"); err == nil {
		t.Fatal("expected unauthorized card fetch error")
	}

	client := NewClient(env.httpURL+"/", env.token, env.secret, httpClient)
	caller := testCaller("sess-client", 7)
	task, err := client.SendMessage(ctx, caller, "demo.echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if task.State != TaskCompleted || task.ID == "" || len(task.Artifacts) != 1 {
		t.Fatalf("task = %+v", task)
	}
	got, err := client.GetTask(ctx, caller, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.ID != task.ID || got.State != TaskCompleted || !bytes.Equal(got.Artifacts[0].Data, task.Artifacts[0].Data) {
		t.Fatalf("GetTask task = %+v, want %+v", got, task)
	}

	_, err = client.CancelTask(ctx, caller, task.ID)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != RPCTaskNotCancelable {
		t.Fatalf("CancelTask error = %v, want rpc code %d", err, RPCTaskNotCancelable)
	}
	_, err = client.GetTask(ctx, testCaller("sess-other", 7), task.ID)
	rpcErr = nil
	if !errors.As(err, &rpcErr) || rpcErr.Code != RPCTaskNotFound {
		t.Fatalf("cross-session GetTask error = %v, want rpc code %d", err, RPCTaskNotFound)
	}
}

// Fails if the client leaks the buyer bearer to a subagent other than via the
// request header, or if the server forwards the header into persisted task
// data/events.
func TestBuyerTokenForwardedOnInternalRequestOnly(t *testing.T) {
	var gotToken string
	var gotOK bool
	store := NewMemoryTaskStore()
	secret := DeriveSecret("control-token")
	srv, err := NewServer("demo", testCard(), store, "control-token", secret, map[string]SkillHandler{
		"demo.echo": func(ctx context.Context, req SkillRequest) (SkillResult, error) {
			gotToken, gotOK = BuyerTokenFromContext(ctx)
			return echoHandler()(ctx, req)
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := NewClient(ts.URL, "control-token", secret, ts.Client())
	caller := testCaller("sess-buyer", 1)

	ctx := WithBuyerToken(context.Background(), "buyer-jwt-secret")
	task, err := client.SendMessage(ctx, caller, "demo.echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("SendMessage with buyer token: %v", err)
	}
	if !gotOK || gotToken != "buyer-jwt-secret" {
		t.Fatalf("handler buyer token = %q, ok=%v", gotToken, gotOK)
	}
	raw, _ := json.Marshal(task)
	if strings.Contains(string(raw), "buyer-jwt-secret") {
		t.Fatalf("task leaked buyer bearer: %s", raw)
	}
	for _, event := range store.Events() {
		rawEvent, _ := json.Marshal(event)
		if strings.Contains(string(rawEvent), "buyer-jwt-secret") {
			t.Fatalf("event leaked buyer bearer: %s", rawEvent)
		}
	}

	// Without a token in context the client sends no header and the handler sees none.
	gotToken, gotOK = "", true
	if _, err := client.SendMessage(context.Background(), caller, "demo.echo", json.RawMessage(`{"text":"hi"}`)); err != nil {
		t.Fatalf("SendMessage without buyer token: %v", err)
	}
	if gotOK || gotToken != "" {
		t.Fatalf("handler saw unintended buyer token = %q, ok=%v", gotToken, gotOK)
	}

	// A malformed header is treated as absent.
	gotToken, gotOK = "", true
	headers := map[string]string{
		HeaderControlToken:       "control-token",
		HeaderBuyerAuthorization: "buyer-jwt-secret",
	}
	payload, sig, err := SignCallerContext(secret, caller)
	if err != nil {
		t.Fatalf("SignCallerContext: %v", err)
	}
	headers[HeaderCallerContext] = payload
	headers[HeaderCallerSignature] = sig
	body := `{"jsonrpc":"2.0","id":1,"method":"message/send","params":{"agent_id":"demo","skill":"demo.echo","message":{"role":"user","parts":[{"type":"data","data":{"text":"hi"}}]}}}`
	if status, resp := doRPCWithHeaders(t, ts.URL, headers, body); status != http.StatusOK || resp.Error != nil {
		t.Fatalf("malformed buyer header rpc status=%d error=%+v", status, resp.Error)
	}
	if gotOK || gotToken != "" {
		t.Fatalf("malformed buyer header was forwarded: token=%q ok=%v", gotToken, gotOK)
	}
}

func TestInternalClientRejectsRedirects(t *testing.T) {
	secret := DeriveSecret("control-token")
	var targetHits int
	var targetHeaders http.Header
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		targetHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/stolen", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	client := NewClient(redirector.URL, "control-token", secret, redirector.Client())
	ctx := WithBuyerToken(context.Background(), "buyer-jwt-secret")
	if _, err := client.SendMessage(ctx, testCaller("sess-buyer", 1), "demo.echo", json.RawMessage(`{"text":"hi"}`)); err == nil {
		t.Fatal("SendMessage followed a redirect instead of failing closed")
	}
	if _, err := FetchCard(ctx, redirector.Client(), redirector.URL, "control-token"); err == nil {
		t.Fatal("FetchCard followed a redirect instead of failing closed")
	}
	if targetHits != 0 {
		t.Fatalf("redirect target received %d requests; leaked headers=%v", targetHits, targetHeaders)
	}
}
