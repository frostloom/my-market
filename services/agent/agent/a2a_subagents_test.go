package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
