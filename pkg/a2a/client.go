package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type Client struct {
	baseURL       string
	internalToken string
	secret        []byte
	cli           *http.Client
}

// internalHTTPClient clones cli so internal A2A calls never follow redirects:
// the headers carry control credentials and, for commerce skills, the buyer
// bearer, which net/http would otherwise replay to a redirect target.
func internalHTTPClient(cli *http.Client) *http.Client {
	if cli == nil {
		cli = http.DefaultClient
	}
	cloned := *cli
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &cloned
}

func NewClient(baseURL, internalToken string, secret []byte, cli *http.Client) *Client {
	return &Client{
		baseURL:       strings.TrimRight(baseURL, "/"),
		internalToken: internalToken,
		secret:        append([]byte(nil), secret...),
		cli:           internalHTTPClient(cli),
	}
}

func (c *Client) SendMessage(ctx context.Context, caller CallerContext, skill string, input json.RawMessage) (*Task, error) {
	params := SendMessageParams{
		Skill: skill,
		Message: Message{
			Role:  "user",
			Parts: []Part{{Type: "data", Data: input}},
		},
	}
	var task Task
	if err := c.call(ctx, caller, "message/send", params, &task); err != nil {
		return nil, err
	}
	return &task, nil
}

// DecideAction forwards a card decision to a subagent that owns the action.
func (c *Client) DecideAction(ctx context.Context, caller CallerContext, req ActionDecisionRequest) (*ActionDecisionResult, error) {
	var result ActionDecisionResult
	if err := c.call(ctx, caller, "actions/decide", req, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) GetTask(ctx context.Context, caller CallerContext, taskID string) (*Task, error) {
	var task Task
	if err := c.call(ctx, caller, "tasks/get", GetTaskParams{TaskID: taskID}, &task); err != nil {
		return nil, err
	}
	return &task, nil
}

func (c *Client) CancelTask(ctx context.Context, caller CallerContext, taskID string) (*Task, error) {
	var task Task
	if err := c.call(ctx, caller, "tasks/cancel", CancelTaskParams{TaskID: taskID}, &task); err != nil {
		return nil, err
	}
	return &task, nil
}

func (c *Client) call(ctx context.Context, caller CallerContext, method string, params any, out any) error {
	payload, signature, err := SignCallerContext(c.secret, caller)
	if err != nil {
		return err
	}
	requestBody, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{
		JSONRPC: "2.0",
		ID:      1,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return fmt.Errorf("a2a: encode request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(requestBody))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(HeaderControlToken, c.internalToken)
	request.Header.Set(HeaderCallerContext, payload)
	request.Header.Set(HeaderCallerSignature, signature)
	if token, ok := BuyerTokenFromContext(ctx); ok {
		request.Header.Set(HeaderBuyerAuthorization, "Bearer "+token)
	}

	response, err := c.cli.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return err
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("a2a: http status %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *RPCError       `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("a2a: decode response: %w", err)
	}
	if envelope.Error != nil {
		return envelope.Error
	}
	if out != nil {
		if len(envelope.Result) == 0 {
			return errors.New("a2a: empty rpc result")
		}
		if err := json.Unmarshal(envelope.Result, out); err != nil {
			return fmt.Errorf("a2a: decode result: %w", err)
		}
	}
	return nil
}

// FetchCard fetches and validates an agent card from
// {baseURL}/.well-known/agent-card.json using the internal control token.
func FetchCard(ctx context.Context, cli *http.Client, baseURL, internalToken string) (AgentCard, error) {
	var zero AgentCard
	cli = internalHTTPClient(cli)
	url := strings.TrimRight(baseURL, "/") + cardPathSuffix
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return zero, err
	}
	request.Header.Set(HeaderControlToken, internalToken)
	response, err := cli.Do(request)
	if err != nil {
		return zero, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return zero, err
	}
	if response.StatusCode != http.StatusOK {
		return zero, fmt.Errorf("a2a: fetch card http status %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
	}
	var card AgentCard
	if err := json.Unmarshal(raw, &card); err != nil {
		return zero, fmt.Errorf("a2a: decode agent card: %w", err)
	}
	if err := ValidateCard(card); err != nil {
		return zero, err
	}
	return card, nil
}
