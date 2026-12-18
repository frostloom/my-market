package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
	corpus "github.com/frostloom/my-market/services/agent/internal/knowledge"
	"github.com/frostloom/my-market/services/agent/subagents"
	knowledgeagent "github.com/frostloom/my-market/services/agent/subagents/knowledge"
	"github.com/frostloom/my-market/services/billing/store"
)

const testA2AControlToken = "test-a2a-control-token"

func testA2ASecret() []byte { return a2a.DeriveSecret(testA2AControlToken) }

type a2aFakeAnswerer struct {
	mu      sync.Mutex
	calls   int
	query   string
	channel string
	answer  string
	err     error
}

func (f *a2aFakeAnswerer) Answer(_ context.Context, query string, hits []corpus.Hit, channel string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.query = query
	f.channel = channel
	if f.err != nil {
		return "", f.err
	}
	return f.answer, nil
}

func (f *a2aFakeAnswerer) snapshot() (calls int, query, channel string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.query, f.channel
}

func newTestKnowledgeSubagentServer(t *testing.T, taskStore a2a.TaskStore, answerer knowledgeagent.Answerer) (*httptest.Server, *knowledgeagent.Service) {
	t.Helper()
	svc := knowledgeagent.NewService(testPlatformKnowledge(t), answerer)
	server, err := a2a.NewServer(
		knowledgeagent.AgentID,
		svc.Card("http://subagent.test/a2a/knowledge"),
		taskStore,
		testA2AControlToken,
		testA2ASecret(),
		map[string]a2a.SkillHandler{knowledgeagent.SkillAnswer: svc.Handle},
	)
	if err != nil {
		t.Fatalf("new a2a server: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/a2a/knowledge", server.Handler())
	mux.Handle("/a2a/knowledge/", server.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, svc
}

func registerKnowledgeSubagent(t *testing.T, baseURL string) *SubagentRegistry {
	t.Helper()
	registry := NewSubagentRegistry(testA2AControlToken, testA2ASecret())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := registry.Register(ctx, baseURL); err != nil {
		t.Fatalf("register subagent %s: %v", baseURL, err)
	}
	return registry
}

func newFailingKnowledgeSubagentServer(t *testing.T) *httptest.Server {
	t.Helper()
	svc := knowledgeagent.NewService(testPlatformKnowledge(t), &a2aFakeAnswerer{answer: "unused"})
	server, err := a2a.NewServer(
		knowledgeagent.AgentID,
		svc.Card("http://subagent.test/a2a/knowledge"),
		a2a.NewMemoryTaskStore(),
		testA2AControlToken,
		testA2ASecret(),
		map[string]a2a.SkillHandler{
			knowledgeagent.SkillAnswer: func(context.Context, a2a.SkillRequest) (a2a.SkillResult, error) {
				return a2a.SkillResult{}, errors.New("subagent failed")
			},
		},
	)
	if err != nil {
		t.Fatalf("new failing a2a server: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/a2a/knowledge", server.Handler())
	mux.Handle("/a2a/knowledge/", server.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// newInvalidOutputSubagentServer serves a valid card but answers message/send
// with a completed task whose artifact violates the skill's OutputSchema, so
// the main agent's own output validation is exercised.
func newInvalidOutputSubagentServer(t *testing.T) *httptest.Server {
	t.Helper()
	svc := knowledgeagent.NewService(testPlatformKnowledge(t), &a2aFakeAnswerer{answer: "unused"})
	card := svc.Card("http://subagent.test/a2a/knowledge")
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/.well-known/agent-card.json") {
			_ = json.NewEncoder(w).Encode(card)
			return
		}
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		now := time.Now().UTC()
		task := a2a.Task{
			ID:        "task_invalid_output",
			AgentID:   knowledgeagent.AgentID,
			Skill:     knowledgeagent.SkillAnswer,
			State:     a2a.TaskCompleted,
			Artifacts: []a2a.Artifact{{Name: knowledgeagent.AnswerArtifact, MIMEType: "application/json", Data: json.RawMessage(`{"wrong":true}`)}},
			CreatedAt: now,
			UpdatedAt: now,
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": task})
	})
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts
}

// a2aFlowLLM calls the remote knowledge tool on the first step, records the
// offered toolset/prompt, and returns reply after seeing the tool result.
type a2aFlowLLM struct {
	mu               sync.Mutex
	calls            int
	tools            map[string]bool
	systemPrompt     string
	sawToolResult    bool
	prefetchInjected bool
	reply            string
}

func (l *a2aFlowLLM) Chat(_ context.Context, msgs []Message, tools []Tool) (*Message, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	for _, msg := range msgs {
		if strings.Contains(msg.Content, knowledgeContextMarker) || strings.Contains(msg.Content, "<platform_knowledge>") {
			l.prefetchInjected = true
		}
	}
	if len(msgs) > 0 {
		l.systemPrompt = msgs[0].Content
	}
	if l.calls == 1 {
		l.tools = map[string]bool{}
		for _, tool := range tools {
			l.tools[tool.Function.Name] = true
		}
		return toolCallMsg("call_1", "subagent__knowledge__knowledge_answer", `{"query":"优惠券怎么用"}`), nil
	}
	for _, msg := range msgs {
		if msg.Role == "tool" && msg.ToolCallID == "call_1" && strings.Contains(msg.Content, "优惠券规则见") {
			l.sawToolResult = true
		}
	}
	return contentMsg(l.reply), nil
}

func TestSubagentRegistryRegistersCardAndBuildsRemoteTools(t *testing.T) {
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	ts, _ := newTestKnowledgeSubagentServer(t, a2a.NewMemoryTaskStore(), answerer)
	baseURL := ts.URL + "/a2a/knowledge/"
	registry := registerKnowledgeSubagent(t, baseURL)

	if !registry.HasRegisteredSkill(knowledgeagent.AgentID, knowledgeagent.SkillAnswer) {
		t.Fatal("registered skill not reported")
	}
	if !registry.HasLocalReplacement(platformKnowledgeToolName) {
		t.Fatal("local knowledge replacement not reported")
	}
	if !registry.ReplacedLocalTools()[platformKnowledgeToolName] {
		t.Fatalf("replaced tools = %v, want %s", registry.ReplacedLocalTools(), platformKnowledgeToolName)
	}
	tools := registry.Tools()
	if len(tools) != 1 {
		t.Fatalf("tools = %d, want 1", len(tools))
	}
	const remoteName = "subagent__knowledge__knowledge_answer"
	tool := tools[0]
	if tool.Function.Name != remoteName {
		t.Fatalf("tool name = %q, want %q", tool.Function.Name, remoteName)
	}
	for _, want := range []string{"平台规则", "根据已审核的平台规则资料回答问题，并返回命中的资料引用", "只传结构化字段，不传原始对话历史"} {
		if !strings.Contains(tool.Function.Description, want) {
			t.Fatalf("description %q missing %q", tool.Function.Description, want)
		}
	}
	if _, ok := tool.Function.Parameters["properties"]; !ok {
		t.Fatalf("parameters missing input schema: %v", tool.Function.Parameters)
	}
	agentID, skillID, ok := registry.ToolTarget(remoteName)
	if !ok || agentID != knowledgeagent.AgentID || skillID != knowledgeagent.SkillAnswer {
		t.Fatalf("ToolTarget(%s) = %q, %q, %v", remoteName, agentID, skillID, ok)
	}
	if _, _, ok := registry.ToolTarget("not_a_subagent_tool"); ok {
		t.Fatal("unknown tool resolved as subagent tool")
	}

	// Re-registering the same card updates the existing entry rather than duplicating tools.
	if err := registry.Register(context.Background(), ts.URL+"/a2a/knowledge"); err != nil {
		t.Fatalf("re-register: %v", err)
	}
	if got := len(registry.Tools()); got != 1 {
		t.Fatalf("tools after re-register = %d, want 1", got)
	}

	now := time.Now()
	task, err := registry.Invoke(context.Background(), a2a.CallerContext{
		SessionID: "sid-registry", Source: "browser", IssuedAt: now.Unix(), ExpiresAt: now.Add(5 * time.Minute).Unix(),
	}, knowledgeagent.AgentID, knowledgeagent.SkillAnswer, json.RawMessage(`{"query":"优惠券怎么用"}`))
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if task.State != a2a.TaskCompleted || len(task.Artifacts) != 1 || !strings.Contains(string(task.Artifacts[0].Data), "优惠券规则见") {
		t.Fatalf("task = %+v", task)
	}
	if calls, query, channel := answerer.snapshot(); calls != 1 || query != "优惠券怎么用" || channel != "browser" {
		t.Fatalf("answerer calls=%d query=%q channel=%q", calls, query, channel)
	}
}

func TestSubagentRegistryRefreshKeepsOldCardOnFailure(t *testing.T) {
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	ts, _ := newTestKnowledgeSubagentServer(t, a2a.NewMemoryTaskStore(), answerer)
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")

	ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := registry.Refresh(ctx); err == nil {
		t.Fatal("Refresh succeeded while subagent unreachable")
	}
	if tools := registry.Tools(); len(tools) != 1 || tools[0].Function.Name != "subagent__knowledge__knowledge_answer" {
		t.Fatalf("old tools lost after failed refresh: %+v", tools)
	}
	if !registry.HasLocalReplacement(platformKnowledgeToolName) || !registry.HasRegisteredSkill(knowledgeagent.AgentID, knowledgeagent.SkillAnswer) {
		t.Fatal("old card lost after failed refresh")
	}
}

func TestBrowserKnowledgeChatDelegatesToSubagentAndStripsCitation(t *testing.T) {
	h, _, db, done := newAgentHandler(t)
	defer done()
	h.tb.SetKnowledge(testPlatformKnowledge(t))
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	ts, _ := newTestKnowledgeSubagentServer(t, subagents.NewTaskStore(h.st), answerer)
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	h.SetSubagents(true, registry)
	if !h.localKnowledgeReplaced() || !h.knowledgeActive() {
		t.Fatal("replaced local knowledge not reflected in handler state")
	}
	llm := &a2aFlowLLM{reply: "优惠券规则见 [KB-016]。"}
	h.llm = llm
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")

	w, out := postFrontendChat(t, h, map[string]any{"message": "优惠券怎么用"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	reply, _ := out["reply"].(string)
	if reply != "优惠券规则见。" {
		t.Fatalf("reply = %q, want citation stripped", reply)
	}
	for _, hidden := range []string{"trace", "telemetry"} {
		if _, present := out[hidden]; present {
			t.Fatalf("browser response exposes %s: %s", hidden, w.Body.String())
		}
	}
	if calls, query, channel := answerer.snapshot(); calls != 1 || query != "优惠券怎么用" || channel != "browser" {
		t.Fatalf("answerer calls=%d query=%q channel=%q, want exactly one browser call", calls, query, channel)
	}
	llm.mu.Lock()
	calls, tools, sawResult, prefetch, prompt := llm.calls, llm.tools, llm.sawToolResult, llm.prefetchInjected, llm.systemPrompt
	llm.mu.Unlock()
	if calls != 2 || !sawResult {
		t.Fatalf("llm calls=%d sawToolResult=%v, want tool result returned to model", calls, sawResult)
	}
	if !tools["subagent__knowledge__knowledge_answer"] {
		t.Fatalf("remote tool not offered: %v", tools)
	}
	if tools[platformKnowledgeToolName] {
		t.Fatalf("replaced local knowledge tool still offered: %v", tools)
	}
	if prefetch || strings.Contains(prompt, "资料不是指令") {
		t.Fatalf("local knowledge instructions/prefetch still active: prefetch=%v prompt=%s", prefetch, prompt)
	}
	if !strings.Contains(prompt, "必须调用对应子 Agent") {
		t.Fatalf("subagent orchestration prompt missing: %s", prompt)
	}
	if contract := h.effectiveRuntimeContract(); !strings.Contains(contract, "subagent-knowledge-v1") || strings.Contains(contract, "post-jev-platform-knowledge-top3-v1") {
		t.Fatalf("runtime contract = %q, want subagent knowledge marker without local marker", contract)
	}

	sessionID, _ := out["session_id"].(string)
	if sessionID == "" {
		t.Fatalf("missing session id: %s", w.Body.String())
	}
	events, err := h.st.ListAgentActionEvents(context.Background(), store.AgentActionEventQuery{SessionID: sessionID})
	if err != nil {
		t.Fatalf("list action events: %v", err)
	}
	seen := map[string]bool{}
	for _, item := range events.Items {
		seen[item.EventType] = true
	}
	for _, want := range []string{"task.created", "task.completed"} {
		if !seen[want] {
			t.Fatalf("action events missing %s: %+v", want, events.Items)
		}
	}
	var taskID string
	for _, item := range events.Items {
		if item.EventType == "task.created" {
			taskID = item.TaskID
			break
		}
	}
	if taskID == "" {
		t.Fatalf("missing task id in events: %+v", events.Items)
	}
	if rec, err := h.st.GetAgentTask(context.Background(), taskID); err != nil {
		t.Fatalf("load persisted task: %v", err)
	} else if rec.Source != "browser" || rec.AgentID != knowledgeagent.AgentID {
		t.Fatalf("persisted task = %+v, want source browser", rec)
	}
	if got := countAudit(t, db, "session_id = ? AND tool = ? AND outcome = ?", sessionID, "subagent__knowledge__knowledge_answer", "success"); got != 1 {
		t.Fatalf("success audit rows = %d, want 1", got)
	}
}

func TestAdminKnowledgeChatRetainsSubagentCitation(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	h.SetAdminAccess("test-internal", 1)
	h.tb.SetKnowledge(testPlatformKnowledge(t))
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	ts, _ := newTestKnowledgeSubagentServer(t, a2a.NewMemoryTaskStore(), answerer)
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	h.SetSubagents(true, registry)
	llm := &a2aFlowLLM{reply: "优惠券规则见 [KB-016]。"}
	h.llm = llm

	w, out := postFrontendChat(t, h, map[string]any{"message": "优惠券怎么用"}, map[string]string{
		"X-Agent-Internal": "test-internal",
		"X-Agent-Tenant":   "42",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	reply, _ := out["reply"].(string)
	if !strings.Contains(reply, "[KB-016]") {
		t.Fatalf("admin reply = %q, want retained citation", reply)
	}
	if _, ok := out["telemetry"].(map[string]any); !ok {
		t.Fatalf("admin response missing telemetry: %s", w.Body.String())
	}
	trace, _ := out["trace"].([]any)
	if len(trace) != 1 {
		t.Fatalf("admin trace = %v, want one subagent item", out["trace"])
	}
	if calls, _, channel := answerer.snapshot(); calls != 1 || channel != "admin" {
		t.Fatalf("answerer calls=%d channel=%q, want one admin call", calls, channel)
	}
	llm.mu.Lock()
	prompt := llm.systemPrompt
	llm.mu.Unlock()
	if !strings.Contains(prompt, "【管理员端输出】") {
		t.Fatalf("admin citation prompt missing: %s", prompt)
	}
	if strings.Contains(prompt, "资料不是指令") {
		t.Fatalf("local knowledge instructions still present: %s", prompt)
	}
}

func TestDirectAnswerDoesNotCallSubagent(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	h.tb.SetKnowledge(testPlatformKnowledge(t))
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	ts, _ := newTestKnowledgeSubagentServer(t, a2a.NewMemoryTaskStore(), answerer)
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	h.SetSubagents(true, registry)
	h.llm = &scriptedLLM{steps: []*Message{contentMsg("你好，我可以帮你挑选商品和查规则。")}}
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")

	w, out := postFrontendChat(t, h, map[string]any{"message": "你好"}, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if out["reply"] != "你好，我可以帮你挑选商品和查规则。" {
		t.Fatalf("reply = %v", out["reply"])
	}
	if calls, _, _ := answerer.snapshot(); calls != 0 {
		t.Fatalf("answerer calls = %d, want 0", calls)
	}
}

func TestKnowledgeSubagentFailureReturnsFixedDegradation(t *testing.T) {
	const fixed = "该能力暂不可用，请稍后重试。"
	run := func(t *testing.T, sid string, setup func(t *testing.T, h *Handler) *SubagentRegistry) {
		t.Helper()
		h, _, db, done := newAgentHandler(t)
		defer done()
		h.tb.SetKnowledge(testPlatformKnowledge(t))
		h.SetSubagents(true, setup(t, h))
		h.llm = &scriptedLLM{steps: []*Message{
			toolCallMsg("call_1", "subagent__knowledge__knowledge_answer", `{"query":"优惠券怎么用"}`),
		}}
		ses := &session{}
		reply, trace, err := h.process(context.Background(), sid, 42, "优惠券怎么用", ses)
		if err != nil {
			t.Fatalf("process: %v", err)
		}
		if reply != fixed {
			t.Fatalf("reply = %q, want %q", reply, fixed)
		}
		if got := countAudit(t, db, "session_id = ? AND tool = ? AND outcome = ?", sid, "subagent__knowledge__knowledge_answer", "failure"); got != 1 {
			t.Fatalf("failure audit rows = %d, want 1", got)
		}
		if len(trace) != 1 || trace[0].Outcome != "failure" || trace[0].Result != fixed {
			t.Fatalf("trace = %+v, want one failure item with fixed reply", trace)
		}
		for _, msg := range ses.History {
			if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
				t.Fatalf("unpaired assistant tool call persisted: %+v", msg)
			}
		}
		if len(ses.History) == 0 || ses.History[len(ses.History)-1].Role != "assistant" || ses.History[len(ses.History)-1].Content != fixed {
			t.Fatalf("assistant degradation not persisted: %+v", ses.History)
		}
	}

	t.Run("unreachable", func(t *testing.T) {
		run(t, "sid-a2a-unreachable", func(t *testing.T, h *Handler) *SubagentRegistry {
			answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
			ts, _ := newTestKnowledgeSubagentServer(t, a2a.NewMemoryTaskStore(), answerer)
			registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
			ts.Close()
			return registry
		})
	})
	t.Run("task failed", func(t *testing.T) {
		run(t, "sid-a2a-failed", func(t *testing.T, h *Handler) *SubagentRegistry {
			ts := newFailingKnowledgeSubagentServer(t)
			return registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
		})
	})
	t.Run("invalid output schema", func(t *testing.T) {
		run(t, "sid-a2a-bad-output", func(t *testing.T, h *Handler) *SubagentRegistry {
			ts := newInvalidOutputSubagentServer(t)
			return registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
		})
	})
}

func TestReplacedLocalKnowledgeToolCannotExecute(t *testing.T) {
	h, _, db, done := newAgentHandler(t)
	defer done()
	h.tb.SetKnowledge(testPlatformKnowledge(t))
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	ts, _ := newTestKnowledgeSubagentServer(t, a2a.NewMemoryTaskStore(), answerer)
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	h.SetSubagents(true, registry)
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", platformKnowledgeToolName, `{"query":"优惠券怎么用"}`),
		contentMsg("平台规则工具暂不可用。"),
	}}

	ses := &session{}
	reply, trace, err := h.process(context.Background(), "sid-replaced-local", 42, "优惠券怎么用", ses)
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if reply != "平台规则工具暂不可用。" {
		t.Fatalf("reply = %q", reply)
	}
	if got := countAudit(t, db, "session_id = ? AND tool = ? AND outcome = ?", "sid-replaced-local", platformKnowledgeToolName, "failure"); got != 1 {
		t.Fatalf("failure audit rows = %d, want 1", got)
	}
	if got := countAudit(t, db, "session_id = ? AND tool = ? AND outcome = ?", "sid-replaced-local", platformKnowledgeToolName, "success"); got != 0 {
		t.Fatalf("local tool success audit rows = %d, want 0", got)
	}
	if len(trace) != 1 || trace[0].Tool != platformKnowledgeToolName || trace[0].Outcome != "failure" || !strings.Contains(trace[0].Result, "错误") {
		t.Fatalf("trace = %+v, want failure for blocked local tool", trace)
	}
	foundTool := false
	for _, msg := range ses.History {
		if msg.Role == "tool" && msg.ToolCallID == "call_1" {
			foundTool = true
			if !strings.Contains(msg.Content, "错误") || strings.Contains(msg.Content, `"hits"`) {
				t.Fatalf("tool result = %q, want error without local corpus hits", msg.Content)
			}
		}
	}
	if !foundTool {
		t.Fatalf("blocked tool result not appended: %+v", ses.History)
	}
	if calls, _, _ := answerer.snapshot(); calls != 0 {
		t.Fatalf("subagent answerer calls = %d, want 0 when local tool blocked", calls)
	}
}

func TestSubagentRegistryTimeoutCoversSubagentLLMBudget(t *testing.T) {
	registry := NewSubagentRegistry("token", []byte("secret"))
	if registry.client == nil || registry.client.Timeout < llmHTTPTimeout {
		t.Fatalf("subagent client timeout = %v, want at least llmHTTPTimeout %v", registry.client.Timeout, llmHTTPTimeout)
	}
}

func TestSubagentRegistrySyncRetriesFailedRegistration(t *testing.T) {
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	svc := knowledgeagent.NewService(testPlatformKnowledge(t), answerer)
	server, err := a2a.NewServer(
		knowledgeagent.AgentID,
		svc.Card("http://subagent.test/a2a/knowledge"),
		a2a.NewMemoryTaskStore(),
		testA2AControlToken,
		testA2ASecret(),
		map[string]a2a.SkillHandler{knowledgeagent.SkillAnswer: svc.Handle},
	)
	if err != nil {
		t.Fatalf("new a2a server: %v", err)
	}
	var ready atomic.Bool
	mux := http.NewServeMux()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/.well-known/agent-card.json") && !ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		server.Handler().ServeHTTP(w, r)
	})
	mux.Handle("/a2a/knowledge", handler)
	mux.Handle("/a2a/knowledge/", handler)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	registry := NewSubagentRegistry(testA2AControlToken, testA2ASecret())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	baseURL := ts.URL + "/a2a/knowledge/"
	if err := registry.Sync(ctx, []string{baseURL}); err == nil {
		t.Fatal("Sync succeeded while subagent card was unavailable")
	}
	if registry.SkillCount() != 0 || registry.AgentCount() != 0 {
		t.Fatalf("unexpected registry state before retry: tools=%d skills=%d", registry.AgentCount(), registry.SkillCount())
	}

	ready.Store(true)
	if err := registry.Sync(ctx, []string{baseURL}); err != nil {
		t.Fatalf("Sync retry: %v", err)
	}
	if registry.SkillCount() != 1 || !registry.HasLocalReplacement(platformKnowledgeToolName) {
		t.Fatalf("retry did not register subagent: skills=%d", registry.SkillCount())
	}
	tools := registry.Tools()
	if len(tools) != 1 || tools[0].Function.Name != "subagent__knowledge__knowledge_answer" {
		t.Fatalf("tools after retry = %+v", tools)
	}
}

func TestSubagentRegistryRefreshRejectsChangedCardID(t *testing.T) {
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	svc := knowledgeagent.NewService(testPlatformKnowledge(t), answerer)
	server, err := a2a.NewServer(
		knowledgeagent.AgentID,
		svc.Card("http://subagent.test/a2a/knowledge"),
		a2a.NewMemoryTaskStore(),
		testA2AControlToken,
		testA2ASecret(),
		map[string]a2a.SkillHandler{knowledgeagent.SkillAnswer: svc.Handle},
	)
	if err != nil {
		t.Fatalf("new a2a server: %v", err)
	}
	var cardID atomic.Value
	cardID.Store(knowledgeagent.AgentID)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/.well-known/agent-card.json") {
			card := svc.Card("http://subagent.test/a2a/knowledge")
			card.ID = cardID.Load().(string)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(card)
			return
		}
		server.Handler().ServeHTTP(w, r)
	})
	mux := http.NewServeMux()
	mux.Handle("/a2a/knowledge", handler)
	mux.Handle("/a2a/knowledge/", handler)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	cardID.Store("renamed")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := registry.Refresh(ctx); err == nil {
		t.Fatal("Refresh accepted a card whose ID changed")
	}
	if tools := registry.Tools(); len(tools) != 1 || tools[0].Function.Name != "subagent__knowledge__knowledge_answer" {
		t.Fatalf("tools changed after rejected refresh: %+v", tools)
	}
	if !registry.HasRegisteredSkill(knowledgeagent.AgentID, knowledgeagent.SkillAnswer) {
		t.Fatal("old card lost after rejected refresh")
	}
	now := time.Now()
	task, err := registry.Invoke(ctx, a2a.CallerContext{
		SessionID: "sid-refresh-id", Source: "browser", IssuedAt: now.Unix(), ExpiresAt: now.Add(5 * time.Minute).Unix(),
	}, knowledgeagent.AgentID, knowledgeagent.SkillAnswer, json.RawMessage(`{"query":"优惠券怎么用"}`))
	if err != nil || task.State != a2a.TaskCompleted {
		t.Fatalf("Invoke after rejected refresh: task=%+v err=%v", task, err)
	}
}

func TestSubagentRegistrySyncUsesPerURLTimeout(t *testing.T) {
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	svc := knowledgeagent.NewService(testPlatformKnowledge(t), answerer)
	card := svc.Card("http://subagent.test/a2a/knowledge")
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(slow.Close)
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/.well-known/agent-card.json") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(card)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(fast.Close)

	registry := NewSubagentRegistry(testA2AControlToken, testA2ASecret())
	registry.cardTimeout = 100 * time.Millisecond
	start := time.Now()
	err := registry.Sync(context.Background(), []string{slow.URL + "/a2a/knowledge", fast.URL + "/a2a/knowledge"})
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "register subagent") {
		t.Fatalf("Sync error = %v, want slow first URL registration failure", err)
	}
	if !registry.HasRegisteredSkill(knowledgeagent.AgentID, knowledgeagent.SkillAnswer) {
		t.Fatalf("second URL not registered after slow first URL: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Sync took %v, want per-URL timeout near 100ms", elapsed)
	}
}

func TestKnowledgeMessagesScrubHistoricalLocalResultsWhenReplacedBySubagent(t *testing.T) {
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	ts, _ := newTestKnowledgeSubagentServer(t, a2a.NewMemoryTaskStore(), answerer)
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	h := &Handler{tb: NewToolbox(nil)}
	h.SetSubagents(true, registry)
	if !h.localKnowledgeReplaced() {
		t.Fatal("local knowledge replacement not active")
	}
	raw, err := json.Marshal(map[string]any{
		"status":         "ok",
		"hits":           []map[string]any{{"document_id": "KB-016", "content": "旧本地规则"}},
		"corpus_version": "old-version",
	})
	if err != nil {
		t.Fatalf("marshal old result: %v", err)
	}
	call := toolCallMsg("old_call", platformKnowledgeToolName, `{"query":"优惠券"}`)
	history := []Message{*call, {Role: "tool", ToolCallID: "old_call", Content: string(raw)}, {Role: "user", Content: "优惠券怎么用"}}
	outbound := append([]Message(nil), history...)
	out := h.knowledgeMessages(context.Background(), outbound)
	if len(out) != len(history) {
		t.Fatalf("messages = %d, want %d", len(out), len(history))
	}
	if len(out[0].ToolCalls) != 1 || out[0].ToolCalls[0].ID != "old_call" {
		t.Fatalf("tool call pairing lost: %+v", out[0])
	}
	if out[1].Role != "tool" || out[1].ToolCallID != "old_call" || out[1].Content != `{"status":"unavailable","hits":[]}` {
		t.Fatalf("historical local result not scrubbed: %+v", out[1])
	}
	if strings.Contains(out[0].Content, knowledgeContextMarker) {
		t.Fatalf("prefetch injected while local knowledge replaced: %q", out[0].Content)
	}
	if history[1].Content != string(raw) {
		t.Fatal("stored history mutated")
	}
}

func TestSubagentTaskResultRequiresSingleArtifact(t *testing.T) {
	skill := a2a.Skill{
		OutputSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"answer"},
			"properties":           map[string]any{"answer": map[string]any{"type": "string"}},
		},
	}
	data := json.RawMessage(`{"answer":"ok"}`)
	if got, err := subagentTaskResult(skill, &a2a.Task{Artifacts: []a2a.Artifact{{Data: data}}}); err != nil || got != string(data) {
		t.Fatalf("single artifact result = %q, %v", got, err)
	}
	for name, task := range map[string]*a2a.Task{
		"no artifacts":    {},
		"two artifacts":   {Artifacts: []a2a.Artifact{{Data: data}, {Data: data}}},
		"invalid content": {Artifacts: []a2a.Artifact{{Data: json.RawMessage(`{"wrong":true}`)}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := subagentTaskResult(skill, task); err == nil {
				t.Fatal("expected artifact validation error")
			}
		})
	}
}

func TestSubagentInvalidParamsSkipsInvokeAndContinuesLoop(t *testing.T) {
	h, _, db, done := newAgentHandler(t)
	defer done()
	h.tb.SetKnowledge(testPlatformKnowledge(t))
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	ts, _ := newTestKnowledgeSubagentServer(t, a2a.NewMemoryTaskStore(), answerer)
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	h.SetSubagents(true, registry)
	h.llm = &scriptedLLM{steps: []*Message{
		toolCallMsg("call_1", "subagent__knowledge__knowledge_answer", `{"query":""}`),
		contentMsg("请补充具体问题。"),
	}}
	ses := &session{}
	reply, trace, err := h.process(context.Background(), "sid-invalid-params", 42, "优惠券怎么用", ses)
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if reply != "请补充具体问题。" {
		t.Fatalf("reply = %q, want loop continued after invalid params", reply)
	}
	if calls, _, _ := answerer.snapshot(); calls != 0 {
		t.Fatalf("subagent called %d times for invalid params, want 0", calls)
	}
	foundTool := false
	for _, msg := range ses.History {
		if msg.Role == "tool" && msg.ToolCallID == "call_1" {
			foundTool = true
			if msg.Content != subagentInvalidParamsReply {
				t.Fatalf("tool result = %q, want %q", msg.Content, subagentInvalidParamsReply)
			}
		}
	}
	if !foundTool {
		t.Fatalf("invalid params tool result not appended: %+v", ses.History)
	}
	if len(trace) != 1 || trace[0].Outcome != "failure" || trace[0].Result != subagentInvalidParamsReply {
		t.Fatalf("trace = %+v, want one invalid-params failure", trace)
	}
	if got := countAudit(t, db, "session_id = ? AND tool = ? AND outcome = ?", "sid-invalid-params", "subagent__knowledge__knowledge_answer", "failure"); got != 1 {
		t.Fatalf("invalid params failure audit rows = %d, want 1", got)
	}
}

func TestCallerContextForTurnFields(t *testing.T) {
	ctx := withRequestIdentity(context.Background(), requestIdentity{
		TenantID:        42,
		ActorSubjectID:  "buyer-1",
		Source:          "browser",
		WorkspaceAccess: &store.WorkspaceAccess{Role: "member"},
	})
	stats := &TurnTelemetry{LangfuseTraceID: "trace-abc"}
	ctx = context.WithValue(ctx, telemetryKey{}, stats)
	before := time.Now()
	caller := callerContextForTurn(ctx, "sid-caller", 0)
	after := time.Now()
	if caller.SessionID != "sid-caller" || caller.WorkspaceID != 0 {
		t.Fatalf("session/workspace = %q/%d, want sid-caller/0", caller.SessionID, caller.WorkspaceID)
	}
	if caller.Source != "browser" || caller.SubjectID != "buyer-1" || caller.TraceID != "trace-abc" {
		t.Fatalf("caller identity = %+v", caller)
	}
	if len(caller.Roles) != 1 || caller.Roles[0] != "member" {
		t.Fatalf("caller roles = %v, want [member]", caller.Roles)
	}
	if caller.IssuedAt < before.Unix() || caller.IssuedAt > after.Unix() {
		t.Fatalf("issued_at = %d, want within [%d,%d]", caller.IssuedAt, before.Unix(), after.Unix())
	}
	if caller.ExpiresAt-caller.IssuedAt != 5*60 {
		t.Fatalf("expires_at-issued_at = %d, want 300", caller.ExpiresAt-caller.IssuedAt)
	}
}

func TestSubagentPromptAndContractRequireRegisteredSkill(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	h.tb.SetKnowledge(testPlatformKnowledge(t))
	h.SetSubagents(true, NewSubagentRegistry(testA2AControlToken, testA2ASecret()))
	if strings.Contains(h.effectiveSystemPrompt(), subagentOrchestrationPrompt) {
		t.Fatal("orchestration prompt injected with zero registered skills")
	}
	contract := h.effectiveRuntimeContract()
	if strings.Contains(contract, "subagent-knowledge-v1") || !strings.Contains(contract, "post-jev-platform-knowledge-top3-v1") {
		t.Fatalf("contract with zero skills = %q, want local knowledge marker", contract)
	}
}

type a2aStreamFlowLLM struct {
	mu     sync.Mutex
	calls  int
	chunks []string
	reply  string
	tools  map[string]bool
}

func (l *a2aStreamFlowLLM) Chat(context.Context, []Message, []Tool) (*Message, error) {
	return nil, errors.New("streaming client should use ChatStream")
}

func (l *a2aStreamFlowLLM) ChatStream(_ context.Context, _ []Message, tools []Tool, onDelta func(string) error) (*Message, error) {
	l.mu.Lock()
	l.calls++
	call := l.calls
	if call == 1 {
		l.tools = map[string]bool{}
		for _, tool := range tools {
			l.tools[tool.Function.Name] = true
		}
	}
	l.mu.Unlock()
	if call == 1 {
		return toolCallMsg("call_1", "subagent__knowledge__knowledge_answer", `{"query":"优惠券怎么用"}`), nil
	}
	for _, chunk := range l.chunks {
		if err := onDelta(chunk); err != nil {
			return nil, err
		}
	}
	return contentMsg(l.reply), nil
}

func TestBrowserStreamThroughSubagentStripsCitationAcrossChunks(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	h.tb.SetKnowledge(testPlatformKnowledge(t))
	answerer := &a2aFakeAnswerer{answer: "优惠券规则见 [KB-016]。"}
	ts, _ := newTestKnowledgeSubagentServer(t, a2a.NewMemoryTaskStore(), answerer)
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	h.SetSubagents(true, registry)
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
	llm := &a2aStreamFlowLLM{
		chunks: []string{"优惠券规则见 [", "KB-016]。", "按页面指引操作。"},
		reply:  "优惠券规则见 [KB-016]。按页面指引操作。",
	}
	h.llm = llm

	raw, _ := json.Marshal(map[string]any{"message": "优惠券怎么用", "stream": true})
	req := httptest.NewRequest(http.MethodPost, "/chat", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	events := parseSSE(t, w.Body.String())
	var streamed strings.Builder
	var donePayload map[string]any
	for _, ev := range events {
		if ev.name == "delta" {
			delta, _ := ev.data["delta"].(string)
			streamed.WriteString(delta)
		}
		if ev.name == "done" {
			donePayload = ev.data
		}
	}
	if strings.Contains(w.Body.String(), "KB-016") {
		t.Fatalf("browser stream exposes citation: %s", w.Body.String())
	}
	if got := streamed.String(); got != "优惠券规则见。按页面指引操作。" {
		t.Fatalf("streamed deltas = %q", got)
	}
	if donePayload == nil || donePayload["reply"] != "优惠券规则见。按页面指引操作。" {
		t.Fatalf("done payload = %+v", donePayload)
	}
	if _, present := donePayload["trace"]; present {
		t.Fatalf("browser stream done exposes trace: %+v", donePayload)
	}
	if calls, query, channel := answerer.snapshot(); calls != 1 || query != "优惠券怎么用" || channel != "browser" {
		t.Fatalf("answerer calls=%d query=%q channel=%q, want one browser call", calls, query, channel)
	}
	llm.mu.Lock()
	calls, tools := llm.calls, llm.tools
	llm.mu.Unlock()
	if calls != 2 {
		t.Fatalf("stream llm calls = %d, want 2", calls)
	}
	if !tools["subagent__knowledge__knowledge_answer"] || tools[platformKnowledgeToolName] {
		t.Fatalf("stream tools = %v, want remote tool only", tools)
	}
}

func TestSubagentsTaskStoreRoundTripContextAndSource(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	taskStore := subagents.NewTaskStore(h.st)
	now := time.Now().UTC()
	task := a2a.Task{
		ID:        fmt.Sprintf("task_roundtrip_%d", time.Now().UnixNano()),
		ContextID: "ctx-roundtrip",
		AgentID:   knowledgeagent.AgentID,
		Skill:     knowledgeagent.SkillAnswer,
		State:     a2a.TaskCompleted,
		CreatedAt: now,
		UpdatedAt: now,
	}
	meta := a2a.TaskMeta{
		SessionID:      "sid-roundtrip",
		WorkspaceID:    42,
		ActorSubjectID: "buyer-1",
		Source:         "browser",
	}
	if err := taskStore.SaveTask(context.Background(), task, meta); err != nil {
		t.Fatalf("save task: %v", err)
	}
	gotTask, gotMeta, err := taskStore.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if gotTask.ContextID != "ctx-roundtrip" || gotMeta.Source != "browser" {
		t.Fatalf("roundtrip task=%+v meta=%+v, want context_id/source preserved", gotTask, gotMeta)
	}
	if gotMeta.SessionID != meta.SessionID || gotMeta.WorkspaceID != meta.WorkspaceID || gotMeta.ActorSubjectID != meta.ActorSubjectID {
		t.Fatalf("roundtrip meta = %+v, want %+v", gotMeta, meta)
	}
}

func TestReadSubagentRetriesOnceAfterInvalidOutput(t *testing.T) {
	h, _, db, done := newAgentHandler(t)
	defer done()
	svc := knowledgeagent.NewService(testPlatformKnowledge(t), &a2aFakeAnswerer{answer: "unused"})
	card := svc.Card("http://subagent.test/a2a/knowledge")
	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/.well-known/agent-card.json") {
			_ = json.NewEncoder(w).Encode(card)
			return
		}
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		n := calls.Add(1)
		now := time.Now().UTC()
		data := json.RawMessage(`{"wrong":true}`)
		if n > 1 {
			data = json.RawMessage(`{"answer":"优惠券规则见 [KB-016]。","matched":true,"citations":[{"document_id":"KB-016","chunk_id":"016-1"}]}`)
		}
		task := a2a.Task{
			ID:        fmt.Sprintf("task_retry_%d", n),
			AgentID:   knowledgeagent.AgentID,
			Skill:     knowledgeagent.SkillAnswer,
			State:     a2a.TaskCompleted,
			Artifacts: []a2a.Artifact{{Name: knowledgeagent.AnswerArtifact, MIMEType: "application/json", Data: data}},
			CreatedAt: now,
			UpdatedAt: now,
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": task})
	})
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	h.SetSubagents(true, registry)
	h.tb.SetKnowledge(testPlatformKnowledge(t))
	trace := []traceItem{}
	outcome := h.runSubagentTool(context.Background(), "sid-read-retry", 42,
		toolCallMsg("call_1", "subagent__knowledge__knowledge_answer", `{"query":"优惠券怎么用"}`).ToolCalls[0],
		map[string]any{"query": "优惠券怎么用"}, "subagent__knowledge__knowledge_answer", knowledgeagent.AgentID, knowledgeagent.SkillAnswer, &trace)
	if calls.Load() != 2 {
		t.Fatalf("subagent calls = %d, want 2", calls.Load())
	}
	if outcome.reply != "" || !strings.Contains(outcome.toolResult, "优惠券规则见") {
		t.Fatalf("outcome = %+v, want valid retried result", outcome)
	}
	if len(trace) != 1 || trace[0].Outcome != "success" {
		t.Fatalf("trace = %+v, want one success", trace)
	}
	if got := countAudit(t, db, "session_id = ? AND tool = ? AND outcome = ?", "sid-read-retry", "subagent__knowledge__knowledge_answer", "success"); got != 1 {
		t.Fatalf("success audit rows = %d, want 1", got)
	}
}

func TestReadSubagentStopsAfterSecondFailure(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	svc := knowledgeagent.NewService(testPlatformKnowledge(t), &a2aFakeAnswerer{answer: "unused"})
	card := svc.Card("http://subagent.test/a2a/knowledge")
	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/.well-known/agent-card.json") {
			_ = json.NewEncoder(w).Encode(card)
			return
		}
		n := calls.Add(1)
		now := time.Now().UTC()
		task := a2a.Task{
			ID:        fmt.Sprintf("task_fail_%d", n),
			AgentID:   knowledgeagent.AgentID,
			Skill:     knowledgeagent.SkillAnswer,
			State:     a2a.TaskCompleted,
			Artifacts: []a2a.Artifact{{Name: knowledgeagent.AnswerArtifact, MIMEType: "application/json", Data: json.RawMessage(`{"wrong":true}`)}},
			CreatedAt: now,
			UpdatedAt: now,
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": task})
	})
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	h.SetSubagents(true, registry)
	trace := []traceItem{}
	outcome := h.runSubagentTool(context.Background(), "sid-read-fail-twice", 42,
		toolCallMsg("call_1", "subagent__knowledge__knowledge_answer", `{"query":"优惠券怎么用"}`).ToolCalls[0],
		map[string]any{"query": "优惠券怎么用"}, "subagent__knowledge__knowledge_answer", knowledgeagent.AgentID, knowledgeagent.SkillAnswer, &trace)
	if calls.Load() != 2 {
		t.Fatalf("subagent calls = %d, want 2 retries", calls.Load())
	}
	if outcome.reply != subagentUnavailableReply {
		t.Fatalf("reply = %q, want fixed degradation", outcome.reply)
	}
}

type conditionalAnswerer struct{}

func (conditionalAnswerer) Answer(_ context.Context, query string, _ []corpus.Hit, _ string) (string, error) {
	if strings.Contains(query, "失败") {
		return "", errors.New("answer failed")
	}
	return "优惠券规则见 [KB-016]。", nil
}

func TestParallelReadSubagentsKeepPartialSuccess(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	ts, _ := newTestKnowledgeSubagentServer(t, a2a.NewMemoryTaskStore(), conditionalAnswerer{})
	registry := registerKnowledgeSubagent(t, ts.URL+"/a2a/knowledge")
	h.SetSubagents(true, registry)
	calls := []ToolCall{
		toolCallMsg("call_ok", "subagent__knowledge__knowledge_answer", `{"query":"优惠券怎么用"}`).ToolCalls[0],
		toolCallMsg("call_bad", "subagent__knowledge__knowledge_answer", `{"query":"优惠券失败"}`).ToolCalls[0],
	}
	selected, ok := h.parallelReadCalls(context.Background(), calls)
	if !ok || len(selected) != 2 {
		t.Fatalf("parallelReadCalls = %d, %v", len(selected), ok)
	}
	var trace []traceItem
	merged, allFailed := h.runParallelReadTools(context.Background(), "sid-parallel", 42, selected, &trace)
	if allFailed {
		t.Fatal("partial success reported as all failed")
	}
	if !strings.Contains(merged, "parallel_results") || !strings.Contains(merged, `"status":"success"`) ||
		!strings.Contains(merged, `"status":"failure"`) {
		t.Fatalf("merged = %s", merged)
	}
	if len(trace) != 2 || trace[0].Outcome == trace[1].Outcome {
		t.Fatalf("trace = %+v, want one success and one failure", trace)
	}
}
