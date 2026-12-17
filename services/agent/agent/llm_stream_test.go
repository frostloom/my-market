package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAIChatStreamAccumulatesDeltasAndUsage(t *testing.T) {
	var sawStream bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sawStream, _ = body["stream"].(bool)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\" [KB-016]\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	client := NewLLMClient(server.URL, "sk-test", "mock-model")
	var deltas []string
	msg, err := client.ChatStream(context.Background(), []Message{{Role: "user", Content: "你好"}}, nil, func(delta string) error {
		deltas = append(deltas, delta)
		return nil
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if !sawStream {
		t.Fatal("request did not set stream=true")
	}
	if strings.Join(deltas, "") != "你好 [KB-016]" {
		t.Fatalf("deltas = %v", deltas)
	}
	if msg.Content != "你好 [KB-016]" {
		t.Fatalf("content = %q", msg.Content)
	}
	if len(msg.ToolCalls) != 0 {
		t.Fatalf("tool calls = %+v", msg.ToolCalls)
	}
}

func TestOpenAIChatStreamAccumulatesToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"search_products\",\"arguments\":\"{\\\"query\\\":\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"灯\\\"}\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	client := NewLLMClient(server.URL, "sk-test", "mock-model")
	msg, err := client.ChatStream(context.Background(), []Message{{Role: "user", Content: "找灯"}}, nil, nil)
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if len(msg.ToolCalls) != 1 {
		t.Fatalf("tool calls = %+v", msg.ToolCalls)
	}
	tc := msg.ToolCalls[0]
	if tc.ID != "call_1" || tc.Type != "function" || tc.Function.Name != "search_products" || tc.Function.Arguments != `{"query":"灯"}` {
		t.Fatalf("tool call = %+v", tc)
	}
}

func TestAnthropicChatStreamDeltasAndToolUse(t *testing.T) {
	cases := []struct {
		name     string
		events   string
		wantText string
		wantTool string
		wantArgs string
	}{
		{
			name: "text",
			events: `event: message_start
data: {"type":"message_start","message":{"stop_reason":null,"usage":{"input_tokens":12,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"规则"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"如下"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}

`,
			wantText: "规则如下",
		},
		{
			name: "tool_use",
			events: `event: message_start
data: {"type":"message_start","message":{"stop_reason":null,"usage":{"input_tokens":12,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_orders"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"page\":"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"1}"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":4}}

`,
			wantTool: "get_orders",
			wantArgs: `{"page":1}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sawStream bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				sawStream, _ = body["stream"].(bool)
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, tc.events)
			}))
			defer server.Close()

			client := NewLLMClient(server.URL+"/anthropic", "sk-test", "mock-model")
			var deltas []string
			msg, err := client.ChatStream(context.Background(), []Message{{Role: "user", Content: "问"}}, nil, func(delta string) error {
				deltas = append(deltas, delta)
				return nil
			})
			if err != nil {
				t.Fatalf("ChatStream: %v", err)
			}
			if !sawStream {
				t.Fatal("request did not set stream=true")
			}
			if strings.Join(deltas, "") != tc.wantText {
				t.Fatalf("deltas = %v, want %q", deltas, tc.wantText)
			}
			if msg.Content != tc.wantText {
				t.Fatalf("content = %q, want %q", msg.Content, tc.wantText)
			}
			if tc.wantTool != "" {
				if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Function.Name != tc.wantTool || msg.ToolCalls[0].Function.Arguments != tc.wantArgs || msg.ToolCalls[0].ID != "toolu_1" {
					t.Fatalf("tool calls = %+v", msg.ToolCalls)
				}
			}
		})
	}
}
