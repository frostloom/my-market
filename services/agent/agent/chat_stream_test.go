package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type chunkedStreamLLM struct {
	mu     sync.Mutex
	chunks []string
	calls  int
}

func (f *chunkedStreamLLM) Chat(context.Context, []Message, []Tool) (*Message, error) {
	return nil, fmt.Errorf("streaming client should use ChatStream")
}

func (f *chunkedStreamLLM) ChatStream(_ context.Context, _ []Message, _ []Tool, onDelta func(string) error) (*Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	var all strings.Builder
	for _, chunk := range f.chunks {
		all.WriteString(chunk)
		if err := onDelta(chunk); err != nil {
			return nil, err
		}
	}
	return contentMsg(all.String()), nil
}

type parsedSSE struct {
	name string
	data map[string]any
}

func parseSSE(t *testing.T, body string) []parsedSSE {
	t.Helper()
	var events []parsedSSE
	var name string
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var payload map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload); err != nil {
				t.Fatalf("decode SSE data %q: %v", line, err)
			}
			events = append(events, parsedSSE{name: name, data: payload})
		}
	}
	return events
}

func TestBrowserStreamFiltersCitationsAcrossChunks(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	token := testBuyerJWT("buyer-1")
	h.jwtVerifier = newFrontendJWTVerifier(token, "buyer-1")
	llm := &chunkedStreamLLM{chunks: []string{"优惠券规则见 [", "KB-016]。", "按页面指引操作。"}}
	h.llm = llm

	raw, _ := json.Marshal(map[string]any{"message": "优惠券怎么用", "stream": true})
	req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	events := parseSSE(t, w.Body.String())
	if len(events) < 3 {
		t.Fatalf("events = %+v, want meta, delta and done", events)
	}
	var streamed strings.Builder
	var donePayload map[string]any
	for _, ev := range events {
		switch ev.name {
		case "meta":
			if sid, _ := ev.data["session_id"].(string); sid == "" {
				t.Fatalf("meta missing session_id: %+v", ev.data)
			}
		case "delta":
			delta, _ := ev.data["delta"].(string)
			streamed.WriteString(delta)
		case "done":
			donePayload = ev.data
		}
	}
	if strings.Contains(w.Body.String(), "KB-016") {
		t.Fatalf("browser stream exposes citation: %s", w.Body.String())
	}
	if got := streamed.String(); got != "优惠券规则见。按页面指引操作。" {
		t.Fatalf("streamed deltas = %q", got)
	}
	if donePayload == nil {
		t.Fatal("missing done event")
	}
	if got := donePayload["reply"]; got != "优惠券规则见。按页面指引操作。" {
		t.Fatalf("done reply = %q", got)
	}
	for _, hidden := range []string{"trace", "telemetry"} {
		if _, present := donePayload[hidden]; present {
			t.Fatalf("browser stream done exposes %s: %+v", hidden, donePayload)
		}
	}
	llm.mu.Lock()
	calls := llm.calls
	llm.mu.Unlock()
	if calls != 1 {
		t.Fatalf("ChatStream calls = %d, want 1", calls)
	}
}

func TestAdminStreamKeepsDiagnostics(t *testing.T) {
	h, _, _, done := newAgentHandler(t)
	defer done()
	h.SetAdminAccess("admin-secret", 1)
	h.llm = &chunkedStreamLLM{chunks: []string{"规则见 [KB-016]。"}}

	raw, _ := json.Marshal(map[string]any{"message": "优惠券怎么用", "stream": true})
	req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(raw))
	req.Header.Set("X-Agent-Internal", "admin-secret")
	req.Header.Set("X-Agent-Tenant", "1")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	events := parseSSE(t, w.Body.String())
	var donePayload map[string]any
	var streamed strings.Builder
	for _, ev := range events {
		if ev.name == "delta" {
			streamed.WriteString(ev.data["delta"].(string))
		}
		if ev.name == "done" {
			donePayload = ev.data
		}
	}
	if got := streamed.String(); got != "规则见 [KB-016]。" {
		t.Fatalf("admin deltas = %q, want citation retained", got)
	}
	if donePayload == nil {
		t.Fatal("missing done event")
	}
	if _, ok := donePayload["trace"]; !ok {
		t.Fatalf("admin done missing trace: %+v", donePayload)
	}
	if _, ok := donePayload["telemetry"]; !ok {
		t.Fatalf("admin done missing telemetry: %+v", donePayload)
	}
}

func TestCitationStreamFilterHoldsPartialMarkers(t *testing.T) {
	f := &citationStreamFilter{enabled: true}
	var out strings.Builder
	for _, part := range []string{"前文 ", "[K", "B-0", "16:2]", " 后文 ", "【K", "B-9】", "尾"} {
		out.WriteString(f.Push(part))
	}
	out.WriteString(f.Flush())
	if got := out.String(); got != "前文 后文尾" {
		t.Fatalf("filtered = %q", got)
	}
}
