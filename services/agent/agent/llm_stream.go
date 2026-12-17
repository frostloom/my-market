package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// llmStreamChat is implemented by LLM clients that can forward answer tokens
// before the full model turn finishes. Scripted test clients fall back to Chat.
type llmStreamChat interface {
	ChatStream(ctx context.Context, messages []Message, tools []Tool, onDelta func(string) error) (*Message, error)
}

type chatStreamRequest struct {
	Model         string             `json:"model"`
	MaxTokens     int                `json:"max_tokens,omitempty"`
	Messages      []Message          `json:"messages"`
	Tools         []Tool             `json:"tools,omitempty"`
	Thinking      *anthropicThinking `json:"thinking,omitempty"`
	Stream        bool               `json:"stream"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options,omitempty"`
}

// ChatStream calls the configured provider with streaming enabled and invokes
// onDelta for each text fragment. It returns the same assembled Message shape
// as Chat so the tool loop can keep its existing validation and confirmation.
func (c *LLMClient) ChatStream(ctx context.Context, messages []Message, tools []Tool, onDelta func(string) error) (result *Message, err error) {
	defer func() { err = c.safeError(err) }()
	if c.apiKey == "" {
		return nil, fmt.Errorf("AGENT_LLM_API_KEY 未配置，AI 客服不可用（请在 env 填入密钥）")
	}
	if onDelta == nil {
		onDelta = func(string) error { return nil }
	}
	if c.proto == protoAnthropic {
		return c.chatAnthropicStream(ctx, messages, tools, onDelta)
	}
	return c.chatOpenAIStream(ctx, messages, tools, onDelta)
}

func (c *LLMClient) chatOpenAIStream(ctx context.Context, messages []Message, tools []Tool, onDelta func(string) error) (result *Message, err error) {
	payload := chatStreamRequest{
		Model: c.model, MaxTokens: c.maxTokens, Messages: messages, Tools: tools,
		Stream: true,
		StreamOptions: &struct {
			IncludeUsage bool `json:"include_usage"`
		}{IncludeUsage: true},
	}
	if c.evaluationDisablesThinking() {
		payload.Thinking = &anthropicThinking{Type: "disabled"}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.requestEndpoint(c.baseURL+"/chat/completions"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	ctx, finishAttempt := beginLLMAttempt(ctx, protoOpenAI)
	req = req.WithContext(ctx)
	observeKnowledgeRequest(ctx, messages)
	defer func() {
		err = c.safeError(err)
		recordLLMExchange(ctx, messages, result)
		observeKnowledgeResponse(ctx, messages, err)
		finishAttempt(err)
	}()
	resp, err := c.cli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("LLM 请求失败: %v", err)
	}
	defer func() { io.Copy(io.Discard, resp.Body); resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var e chatResponse
		_ = json.Unmarshal(raw, &e)
		msg := string(raw)
		if e.Error != nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		return nil, fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, truncate(msg, 200))
	}

	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return nil, err
		}
		var out chatResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("LLM 响应解析失败: %v", err)
		}
		recordProviderUsage(ctx, raw)
		recordOpenAIUsage(ctx, &out)
		if len(out.Choices) == 0 {
			return nil, fmt.Errorf("LLM 返回空 choices")
		}
		msg := &out.Choices[0].Message
		if err := onDelta(msg.Content); err != nil {
			return nil, err
		}
		return msg, nil
	}

	type streamToolCall struct {
		Index    int    `json:"index"`
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	type chunk struct {
		Usage   json.RawMessage `json:"usage"`
		Choices []struct {
			Delta struct {
				Content   string           `json:"content"`
				ToolCalls []streamToolCall `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}

	var content strings.Builder
	calls := map[int]*ToolCall{}
	var usageRaw *chatResponse
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}
		var ch chunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return nil, fmt.Errorf("LLM 流式响应解析失败: %v", err)
		}
		if ch.Error != nil && ch.Error.Message != "" {
			return nil, fmt.Errorf("LLM 返回错误: %s", ch.Error.Message)
		}
		if len(ch.Usage) > 0 && string(ch.Usage) != "null" {
			recordProviderUsage(ctx, []byte(data))
			var parsed chatResponse
			if json.Unmarshal([]byte(data), &parsed) == nil {
				usageRaw = &parsed
			}
		}
		for _, choice := range ch.Choices {
			if choice.Delta.Content != "" {
				content.WriteString(choice.Delta.Content)
				if err := onDelta(choice.Delta.Content); err != nil {
					return nil, err
				}
			}
			for _, tc := range choice.Delta.ToolCalls {
				idx := tc.Index
				existing := calls[idx]
				if existing == nil {
					existing = &ToolCall{Type: "function"}
					calls[idx] = existing
				}
				if tc.ID != "" {
					existing.ID = tc.ID
				}
				if tc.Type != "" {
					existing.Type = tc.Type
				}
				if tc.Function.Name != "" {
					existing.Function.Name += tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					existing.Function.Arguments += tc.Function.Arguments
				}
			}
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return nil, fmt.Errorf("LLM 流式响应读取失败: %v", err)
	}
	if usageRaw != nil {
		recordOpenAIUsage(ctx, usageRaw)
	}
	msg := &Message{Role: "assistant", Content: content.String()}
	for i := 0; i < len(calls); i++ {
		if tc, ok := calls[i]; ok {
			if tc.Type == "" {
				tc.Type = "function"
			}
			if tc.Function.Arguments == "" {
				tc.Function.Arguments = "{}"
			}
			msg.ToolCalls = append(msg.ToolCalls, *tc)
		}
	}
	if msg.Content == "" && len(msg.ToolCalls) == 0 {
		return nil, fmt.Errorf("LLM 返回空内容")
	}
	return msg, nil
}

func recordOpenAIUsage(ctx context.Context, out *chatResponse) {
	if out == nil || out.Usage == nil {
		return
	}
	u := out.Usage
	hit := u.PromptCacheHitTokens
	if hit == nil && u.PromptTokensDetails != nil {
		hit = u.PromptTokensDetails.CachedTokens
	}
	recordLLMUsage(ctx, u.PromptTokens, u.CompletionTokens, hit, u.PromptCacheMissTokens, nil)
}

func (c *LLMClient) chatAnthropicStream(ctx context.Context, messages []Message, tools []Tool, onDelta func(string) error) (result *Message, err error) {
	maxTokens := c.maxTokens
	if maxTokens <= 0 {
		maxTokens = anthropicDefaultMaxTokens
	}
	reqBody, err := buildAnthropicRequest(c.model, messages, tools, maxTokens)
	if err != nil {
		return nil, err
	}
	reqBody.Stream = true
	if c.strictEvaluation {
		reqBody.Thinking = &anthropicThinking{Type: "disabled"}
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}
	url := c.requestEndpoint(strings.TrimRight(c.baseURL, "/") + "/v1/messages")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("x-api-key", c.apiKey)
	req.Header.Set("anthropic-version", "2023-06-01")

	ctx, finishAttempt := beginLLMAttempt(ctx, protoAnthropic)
	req = req.WithContext(ctx)
	observeKnowledgeRequest(ctx, messages)
	defer func() {
		err = c.safeError(err)
		recordLLMExchange(ctx, messages, result)
		observeKnowledgeResponse(ctx, messages, err)
		finishAttempt(err)
	}()
	resp, err := c.cli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("LLM 请求失败: %v", err)
	}
	defer func() { io.Copy(io.Discard, resp.Body); resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var e anthropicResponse
		_ = json.Unmarshal(raw, &e)
		msg := string(raw)
		if e.Error != nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		return nil, fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, truncate(msg, 200))
	}

	type block struct {
		kind string
		text strings.Builder
		id   string
		name string
		args strings.Builder
	}
	blocks := map[int]*block{}
	var order []int
	stopReason := ""
	var inputTokens, outputTokens, cacheRead, cacheCreate *int64

	type streamEvent struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message *struct {
			StopReason string `json:"stop_reason"`
			Usage      *struct {
				InputTokens              *int64 `json:"input_tokens"`
				OutputTokens             *int64 `json:"output_tokens"`
				CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
				CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		} `json:"message"`
		ContentBlock *struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"content_block"`
		Delta *struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			PartialJSON string `json:"partial_json"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage *struct {
			InputTokens              *int64 `json:"input_tokens"`
			OutputTokens             *int64 `json:"output_tokens"`
			CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
			CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
		Error *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev streamEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return nil, fmt.Errorf("LLM 流式响应解析失败: %v", err)
		}
		if ev.Type == "error" && ev.Error != nil {
			return nil, fmt.Errorf("LLM 返回错误: %s", ev.Error.Message)
		}
		if ev.Type == "message_start" && ev.Message != nil {
			stopReason = ev.Message.StopReason
			if u := ev.Message.Usage; u != nil {
				inputTokens, outputTokens, cacheRead, cacheCreate = u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens
			}
		}
		if ev.Type == "content_block_start" && ev.ContentBlock != nil {
			b := &block{kind: ev.ContentBlock.Type, id: ev.ContentBlock.ID, name: ev.ContentBlock.Name}
			blocks[ev.Index] = b
			order = append(order, ev.Index)
		}
		if ev.Type == "content_block_delta" && ev.Delta != nil {
			b := blocks[ev.Index]
			if b == nil {
				b = &block{kind: "text"}
				blocks[ev.Index] = b
				order = append(order, ev.Index)
			}
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					b.text.WriteString(ev.Delta.Text)
					if b.kind == "text" {
						if err := onDelta(ev.Delta.Text); err != nil {
							return nil, err
						}
					}
				}
			case "input_json_delta":
				b.args.WriteString(ev.Delta.PartialJSON)
			}
		}
		if ev.Type == "message_delta" {
			if ev.Delta != nil && ev.Delta.StopReason != "" {
				stopReason = ev.Delta.StopReason
			}
			if ev.Usage != nil {
				if ev.Usage.InputTokens != nil {
					inputTokens = ev.Usage.InputTokens
				}
				if ev.Usage.OutputTokens != nil {
					outputTokens = ev.Usage.OutputTokens
				}
				if ev.Usage.CacheReadInputTokens != nil {
					cacheRead = ev.Usage.CacheReadInputTokens
				}
				if ev.Usage.CacheCreationInputTokens != nil {
					cacheCreate = ev.Usage.CacheCreationInputTokens
				}
			}
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return nil, fmt.Errorf("LLM 流式响应读取失败: %v", err)
	}
	recordLLMUsage(ctx, inputTokens, outputTokens, cacheRead, nil, cacheCreate)

	var content []struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	for _, idx := range order {
		b := blocks[idx]
		switch b.kind {
		case "text":
			content = append(content, struct {
				Type  string          `json:"type"`
				Text  string          `json:"text"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			}{Type: "text", Text: b.text.String()})
		case "tool_use":
			args := b.args.String()
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			content = append(content, struct {
				Type  string          `json:"type"`
				Text  string          `json:"text"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			}{Type: "tool_use", ID: b.id, Name: b.name, Input: json.RawMessage(args)})
		}
	}
	assembled := &anthropicResponse{StopReason: stopReason}
	assembled.Content = content
	return anthropicToMessage(assembled)
}
