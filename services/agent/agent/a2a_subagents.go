package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
)

const (
	subagentUnavailableReply   = "该能力暂不可用，请稍后重试。"
	subagentInvalidParamsReply = "错误：参数不符合技能要求"
	// subagentHTTPTimeout covers a subagent turn that may spend up to
	// llmHTTPTimeout waiting on its own LLM call plus retrieval overhead.
	subagentHTTPTimeout = llmHTTPTimeout + 30*time.Second
	subagentCardTimeout = 5 * time.Second
)

const subagentOrchestrationPrompt = `【子 Agent 调度】直接回答仅用于问候、能力或简单澄清；规则、流程、价格、库存、订单、售后、账户/余额/套餐/账单必须调用对应子 Agent；只传结构化字段，不传原始对话历史；子 Agent 不可用时说明暂不可用，不编造结果。`

type subagentEntry struct {
	baseURL string
	card    a2a.AgentCard
	client  *a2a.Client
}

// SubagentRegistry holds registered remote agent cards and exposes their skills
// as main-agent tools.
type SubagentRegistry struct {
	mu            sync.RWMutex
	internalToken string
	secret        []byte
	client        *http.Client
	cardTimeout   time.Duration
	entries       map[string]*subagentEntry
	order         []string
}

func NewSubagentRegistry(internalToken string, secret []byte) *SubagentRegistry {
	return &SubagentRegistry{
		internalToken: internalToken,
		secret:        append([]byte(nil), secret...),
		client:        &http.Client{Timeout: subagentHTTPTimeout},
		cardTimeout:   subagentCardTimeout,
		entries:       map[string]*subagentEntry{},
	}
}

func (r *SubagentRegistry) cardContext(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := r.cardTimeout
	if timeout <= 0 {
		timeout = subagentCardTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func normalizeSubagentBaseURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// Register fetches and validates the card at baseURL and stores it by card ID.
func (r *SubagentRegistry) Register(ctx context.Context, baseURL string) error {
	baseURL = normalizeSubagentBaseURL(baseURL)
	if baseURL == "" {
		return errors.New("a2a: subagent base URL is required")
	}
	registerCtx, cancel := r.cardContext(ctx)
	defer cancel()
	card, err := a2a.FetchCard(registerCtx, r.client, baseURL, r.internalToken)
	if err != nil {
		return err
	}
	if err := a2a.ValidateCard(card); err != nil {
		return err
	}
	entry := &subagentEntry{
		baseURL: baseURL,
		card:    card,
		client:  a2a.NewClient(baseURL, r.internalToken, r.secret, r.client),
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.entries[card.ID]; !exists {
		r.order = append(r.order, card.ID)
	}
	r.entries[card.ID] = entry
	return nil
}

// Sync registers every configured base URL that is not registered yet,
// retrying URLs that failed at startup, then refreshes registered cards.
func (r *SubagentRegistry) Sync(ctx context.Context, baseURLs []string) error {
	r.mu.RLock()
	registered := make(map[string]bool, len(r.entries))
	for _, entry := range r.entries {
		if entry != nil {
			registered[entry.baseURL] = true
		}
	}
	r.mu.RUnlock()

	var errs []error
	for _, raw := range baseURLs {
		baseURL := normalizeSubagentBaseURL(raw)
		if baseURL == "" || registered[baseURL] {
			continue
		}
		if err := r.Register(ctx, baseURL); err != nil {
			errs = append(errs, fmt.Errorf("register subagent %s: %w", baseURL, err))
			continue
		}
		registered[baseURL] = true
	}
	if err := r.Refresh(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Refresh re-fetches every registered card. Failed entries keep their previous
// card and all failures are returned together. A card whose ID changed is
// rejected so tool names and registry keys stay aligned.
func (r *SubagentRegistry) Refresh(ctx context.Context) error {
	type target struct {
		id      string
		baseURL string
	}
	r.mu.RLock()
	targets := make([]target, 0, len(r.order))
	for _, id := range r.order {
		if entry := r.entries[id]; entry != nil {
			targets = append(targets, target{id: id, baseURL: entry.baseURL})
		}
	}
	r.mu.RUnlock()

	var errs []error
	for _, tg := range targets {
		targetCtx, cancel := r.cardContext(ctx)
		card, err := a2a.FetchCard(targetCtx, r.client, tg.baseURL, r.internalToken)
		cancel()
		if err == nil {
			err = a2a.ValidateCard(card)
		}
		if err == nil && card.ID != tg.id {
			err = fmt.Errorf("card id changed from %q to %q", tg.id, card.ID)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("refresh subagent %s: %w", tg.id, err))
			continue
		}
		r.mu.Lock()
		if entry := r.entries[tg.id]; entry != nil {
			entry.card = card
			entry.client = a2a.NewClient(tg.baseURL, r.internalToken, r.secret, r.client)
		}
		r.mu.Unlock()
	}
	return errors.Join(errs...)
}

func remoteSkillToolName(agentID, skillID string) string {
	return "subagent__" + sanitizeToolNamePart(agentID) + "__" + sanitizeToolNamePart(skillID)
}

func sanitizeToolNamePart(value string) string {
	var b strings.Builder
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// Tools builds main-agent tool definitions from every registered skill.
func (r *SubagentRegistry) Tools() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	tools := make([]Tool, 0)
	for _, id := range r.order {
		entry := r.entries[id]
		if entry == nil {
			continue
		}
		for _, skill := range entry.card.Skills {
			var tool Tool
			tool.Type = "function"
			tool.Function.Name = remoteSkillToolName(entry.card.ID, skill.ID)
			display := skill.DisplayName
			if display == "" {
				display = skill.Name
			}
			if display == "" {
				display = skill.ID
			}
			description := display
			if skill.Description != "" {
				description += "：" + skill.Description
			}
			description += "。只传结构化字段，不传原始对话历史。"
			tool.Function.Description = description
			tool.Function.Parameters = skill.InputSchema
			tools = append(tools, tool)
		}
	}
	return tools
}

func (r *SubagentRegistry) ToolTarget(name string) (agentID, skillID string, ok bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, id := range r.order {
		entry := r.entries[id]
		if entry == nil {
			continue
		}
		for _, skill := range entry.card.Skills {
			if remoteSkillToolName(entry.card.ID, skill.ID) == name {
				return entry.card.ID, skill.ID, true
			}
		}
	}
	return "", "", false
}

func (r *SubagentRegistry) ReplacedLocalTools() map[string]bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	replaced := map[string]bool{}
	for _, id := range r.order {
		entry := r.entries[id]
		if entry == nil {
			continue
		}
		for _, skill := range entry.card.Skills {
			if skill.ReplacesLocalTool != "" {
				replaced[skill.ReplacesLocalTool] = true
			}
		}
	}
	return replaced
}

func (r *SubagentRegistry) HasLocalReplacement(toolName string) bool {
	if toolName == "" {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, id := range r.order {
		entry := r.entries[id]
		if entry == nil {
			continue
		}
		for _, skill := range entry.card.Skills {
			if skill.ReplacesLocalTool == toolName {
				return true
			}
		}
	}
	return false
}

func (r *SubagentRegistry) HasRegisteredSkill(agentID, skillID string) bool {
	_, ok := r.skillDefinition(agentID, skillID)
	return ok
}

func (r *SubagentRegistry) AgentCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	count := 0
	for _, id := range r.order {
		if r.entries[id] != nil {
			count++
		}
	}
	return count
}

func (r *SubagentRegistry) SkillCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	count := 0
	for _, id := range r.order {
		if entry := r.entries[id]; entry != nil {
			count += len(entry.card.Skills)
		}
	}
	return count
}

func (r *SubagentRegistry) skillDefinition(agentID, skillID string) (a2a.Skill, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry := r.entries[agentID]
	if entry == nil {
		return a2a.Skill{}, false
	}
	for _, skill := range entry.card.Skills {
		if skill.ID == skillID {
			return skill, true
		}
	}
	return a2a.Skill{}, false
}

func (r *SubagentRegistry) Invoke(ctx context.Context, caller a2a.CallerContext, agentID, skillID string, input json.RawMessage) (*a2a.Task, error) {
	r.mu.RLock()
	entry := r.entries[agentID]
	var client *a2a.Client
	found := false
	if entry != nil {
		client = entry.client
		for _, skill := range entry.card.Skills {
			if skill.ID == skillID {
				found = true
				break
			}
		}
	}
	r.mu.RUnlock()
	if entry == nil || !found || client == nil {
		return nil, fmt.Errorf("a2a: unknown subagent skill %s/%s", agentID, skillID)
	}
	return client.SendMessage(ctx, caller, skillID, input)
}

// isSubagentWriteSkill reports whether a remote skill replaces a commerce or
// billing write tool that goes through preview + card confirmation.
func isSubagentWriteSkill(skill a2a.Skill) bool {
	return isCommerceWriteTool(skill.ReplacesLocalTool) || isBillingWriteTool(skill.ReplacesLocalTool)
}

// DecideAction routes a card decision to the subagent that owns the action.
func (r *SubagentRegistry) DecideAction(ctx context.Context, caller a2a.CallerContext, agentID string, req a2a.ActionDecisionRequest) (*a2a.ActionDecisionResult, error) {
	r.mu.RLock()
	entry := r.entries[agentID]
	var client *a2a.Client
	if entry != nil {
		client = entry.client
	}
	r.mu.RUnlock()
	if client == nil {
		return nil, fmt.Errorf("a2a: unknown subagent %s", agentID)
	}
	return client.DecideAction(ctx, caller, req)
}

// skillRequiresCommerceBuyer reports whether a subagent skill acts for the
// buyer and therefore needs the buyer's bearer forwarded on the internal call.
func skillRequiresCommerceBuyer(skill a2a.Skill) bool {
	return isCommerceTool(skill.ReplacesLocalTool)
}

// traceToolIs reports whether a trace tool name refers to a local tool either
// directly or through a registered remote skill that replaces it.
func (h *Handler) traceToolIs(traceTool, localTool string) bool {
	if traceTool == localTool {
		return true
	}
	if h.subagents == nil {
		return false
	}
	agentID, skillID, ok := h.subagents.ToolTarget(traceTool)
	if !ok {
		return false
	}
	skill, ok := h.subagents.skillDefinition(agentID, skillID)
	return ok && skill.ReplacesLocalTool == localTool
}

func (h *Handler) SetSubagents(enabled bool, registry *SubagentRegistry) {
	h.subagentsEnabled = enabled
	h.subagents = registry
}

// localKnowledgeReplaced reports whether an enabled registered skill replaces
// the local platform knowledge tool.
func (h *Handler) localKnowledgeReplaced() bool {
	return h.subagentsEnabled && h.subagents != nil && h.subagents.HasLocalReplacement(platformKnowledgeToolName)
}

// knowledgeActive reports whether this turn has any platform knowledge source:
// the local corpus or a remote skill replacing the local tool.
func (h *Handler) knowledgeActive() bool {
	return (h.tb != nil && h.tb.knowledge != nil) || h.localKnowledgeReplaced()
}

func callerContextForTurn(ctx context.Context, sessionID string, tenantID uint64) a2a.CallerContext {
	now := time.Now()
	caller := a2a.CallerContext{
		SessionID:   sessionID,
		WorkspaceID: tenantID,
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(5 * time.Minute).Unix(),
	}
	if identity, ok := requestIdentityFrom(ctx); ok {
		caller.SubjectID = identity.ActorSubjectID
		caller.Source = identity.Source
		if identity.WorkspaceAccess != nil && identity.WorkspaceAccess.Role != "" {
			caller.Roles = []string{identity.WorkspaceAccess.Role}
		}
		if identity.Source == "agent_admin" {
			caller.Roles = append(caller.Roles, "admin")
		}
	}
	if stats := turnTelemetry(ctx); stats != nil {
		caller.TraceID = stats.LangfuseTraceID
	}
	return caller
}

type subagentToolOutcome struct {
	toolResult string
	reply      string
}

func (h *Handler) runSubagentTool(ctx context.Context, sessionID string, tenantID uint64, tc ToolCall, args map[string]any, name, agentID, skillID string, trace *[]traceItem) subagentToolOutcome {
	started := time.Now()
	skill, ok := h.subagents.skillDefinition(agentID, skillID)
	if !ok {
		return h.subagentFailure(ctx, sessionID, tenantID, tc, args, name, started, trace)
	}
	raw := json.RawMessage(strings.TrimSpace(tc.Function.Arguments))
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	raw = normalizeCommerceRemoteInput(skill, raw)
	if err := a2a.ValidateObject(skill.InputSchema, raw); err != nil {
		result := subagentInvalidParamsReply
		h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "failure")
		*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: result, Phase: "subagent", Outcome: "failure", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
		return subagentToolOutcome{toolResult: result}
	}
	if skillRequiresCommerceBuyer(skill) {
		runtime := commerceRuntimeFrom(ctx)
		if runtime == nil {
			result := "错误：" + commerceUnavailable()
			h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "failure")
			*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: result, Phase: "subagent", Outcome: "failure", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
			return subagentToolOutcome{toolResult: result}
		}
		ctx = a2a.WithBuyerToken(ctx, runtime.token)
	}
	// Read skills are retried once on transport, task or output-schema failure:
	// they are side-effect free, and the spec allows one retry before degradation.
	// Write skills never reach this path; their preview/card execution stays
	// single-shot so a lost response can never duplicate a domain write.
	for attempt := 0; attempt < 2; attempt++ {
		caller := callerContextForTurn(ctx, sessionID, tenantID)
		task, err := h.subagents.Invoke(ctx, caller, agentID, skillID, raw)
		if err == nil && task != nil {
			switch task.State {
			case a2a.TaskCompleted:
				result, resultErr := subagentTaskResult(skill, task)
				if resultErr == nil {
					h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "success")
					*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: result, Phase: "subagent", Outcome: "success", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
					return subagentToolOutcome{toolResult: result}
				}
				err = resultErr
			case a2a.TaskFailed:
				if task.Error != nil && task.Error.Code == a2a.TaskErrorCodeUserFacing {
					if message := strings.TrimSpace(task.StatusMessage); message != "" {
						result := "错误：" + message
						h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "failure")
						*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: result, Phase: "subagent", Outcome: "failure", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
						return subagentToolOutcome{toolResult: result}
					}
				}
				err = errors.New("subagent task failed")
			case a2a.TaskInputRequired:
				reply := strings.TrimSpace(task.StatusMessage)
				if reply == "" {
					reply = "请补充必要信息后再试。"
				}
				h.audit(ctx, sessionID, tenantID, name, args, false, "", reply, "clarification")
				*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: reply, Phase: "subagent", Outcome: "clarification", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
				return subagentToolOutcome{reply: reply}
			default:
				err = fmt.Errorf("unexpected subagent task state %q", task.State)
			}
		}
		if err == nil {
			err = errors.New("subagent returned no task")
		}
		if attempt == 0 && ctx.Err() == nil {
			if h.log != nil {
				h.log.Warn("retrying read subagent call", "agent", agentID, "skill", skillID, "err", err)
			}
			continue
		}
		break
	}
	return h.subagentFailure(ctx, sessionID, tenantID, tc, args, name, started, trace)
}

// normalizeCommerceRemoteInput accepts the numeric strings the local commerce
// tools accept (for example {"limit":"10"} or {"product_id":"101"}) before
// applying the strict remote card schema, so replacing a local tool does not
// narrow model-call acceptance.
func normalizeCommerceRemoteInput(skill a2a.Skill, raw json.RawMessage) json.RawMessage {
	if !isCommerceTool(skill.ReplacesLocalTool) {
		return raw
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw
	}
	coerceInt := func(value json.RawMessage) (json.RawMessage, bool) {
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			return value, false
		}
		n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if err != nil {
			return value, false
		}
		return json.RawMessage(strconv.FormatInt(n, 10)), true
	}
	changed := false
	switch skill.ReplacesLocalTool {
	case commerceSearchProducts:
		for _, key := range []string{"shop_id", "limit", "offset"} {
			value, ok := obj[key]
			if !ok {
				continue
			}
			if normalized, ok := coerceInt(value); ok {
				obj[key] = normalized
				changed = true
			}
		}
	case commerceCompareProducts:
		var ids []json.RawMessage
		if err := json.Unmarshal(obj["product_ids"], &ids); err == nil {
			idsChanged := false
			for i := range ids {
				if normalized, ok := coerceInt(ids[i]); ok {
					ids[i] = normalized
					idsChanged = true
				}
			}
			if idsChanged {
				encoded, err := json.Marshal(ids)
				if err != nil {
					return raw
				}
				obj["product_ids"] = encoded
				changed = true
			}
		}
	case commerceAddToCart:
		for _, key := range []string{"product_id", "quantity"} {
			value, ok := obj[key]
			if !ok {
				continue
			}
			if normalized, ok := coerceInt(value); ok {
				obj[key] = normalized
				changed = true
			}
		}
	case commerceBatchAddToCart:
		rawItems, ok := obj["items"]
		if !ok {
			break
		}
		var items []map[string]json.RawMessage
		if err := json.Unmarshal(rawItems, &items); err != nil {
			break
		}
		itemsChanged := false
		for _, item := range items {
			for _, key := range []string{"product_id", "quantity"} {
				value, ok := item[key]
				if !ok {
					continue
				}
				if normalized, ok := coerceInt(value); ok {
					item[key] = normalized
					itemsChanged = true
				}
			}
		}
		if itemsChanged {
			encoded, err := json.Marshal(items)
			if err != nil {
				return raw
			}
			obj["items"] = encoded
			changed = true
		}
	case commerceRequestAfterSale:
		for _, key := range []string{"line_id", "quantity"} {
			value, ok := obj[key]
			if !ok {
				continue
			}
			if normalized, ok := coerceInt(value); ok {
				obj[key] = normalized
				changed = true
			}
		}
	}
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return encoded
}

func (h *Handler) subagentFailure(ctx context.Context, sessionID string, tenantID uint64, tc ToolCall, args map[string]any, name string, started time.Time, trace *[]traceItem) subagentToolOutcome {
	reply := subagentUnavailableReply
	h.audit(ctx, sessionID, tenantID, name, args, false, "", reply, "failure")
	*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: reply, Phase: "subagent", Outcome: "failure", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
	return subagentToolOutcome{reply: reply}
}

func subagentTaskResult(skill a2a.Skill, task *a2a.Task) (string, error) {
	if task == nil || len(task.Artifacts) != 1 {
		return "", errors.New("a2a: task must return exactly one artifact")
	}
	artifact := task.Artifacts[0]
	if err := a2a.ValidateObject(skill.OutputSchema, artifact.Data); err != nil {
		return "", err
	}
	return string(artifact.Data), nil
}

func (h *Handler) blockReplacedLocalTool(ctx context.Context, sessionID string, tenantID uint64, tc ToolCall, args map[string]any, name string, trace *[]traceItem) string {
	started := time.Now()
	result := "错误：工具 " + name + " 已由子 Agent 替代，不能直接调用"
	h.audit(ctx, sessionID, tenantID, name, args, false, "", result, "failure")
	*trace = append(*trace, traceItem{Tool: name, Args: tc.Function.Arguments, ResolvedArgs: jsonString(args), Result: result, Phase: "read", Outcome: "failure", DurationMS: float64(time.Since(started)) / float64(time.Millisecond)})
	return result
}

// parallelReadCall is one remote read skill selected for concurrent execution
// within a single LLM turn. Only side-effect-free skills are eligible.
type parallelReadCall struct {
	tc      ToolCall
	name    string
	agentID string
	skillID string
}

// parallelReadCalls reports whether every tool call in a turn is a registered
// read-only subagent skill that this conversation may invoke. Mixed turns with
// writes, local tools or disallowed billing tools keep the single-call trim.
func (h *Handler) parallelReadCalls(ctx context.Context, calls []ToolCall) ([]parallelReadCall, bool) {
	if h.subagents == nil || len(calls) < 2 {
		return nil, false
	}
	out := make([]parallelReadCall, 0, len(calls))
	for _, tc := range calls {
		name := tc.Function.Name
		agentID, skillID, ok := h.subagents.ToolTarget(name)
		if !ok {
			return nil, false
		}
		skill, ok := h.subagents.skillDefinition(agentID, skillID)
		if !ok || isSubagentWriteSkill(skill) {
			return nil, false
		}
		if isBillingTool(skill.ReplacesLocalTool) && !h.billingRemoteToolAllowed(ctx, skill.ReplacesLocalTool) {
			return nil, false
		}
		if skillRequiresCommerceBuyer(skill) && commerceRuntimeFrom(ctx) == nil {
			return nil, false
		}
		out = append(out, parallelReadCall{tc: tc, name: name, agentID: agentID, skillID: skillID})
	}
	return out, true
}

// runParallelReadTools invokes each read skill concurrently in its own task.
// Successful results are preserved when another call fails; the caller only
// receives a unified failure reply when every call failed.
func (h *Handler) runParallelReadTools(ctx context.Context, sessionID string, tenantID uint64,
	calls []parallelReadCall, trace *[]traceItem) (string, bool) {
	type result struct {
		call    parallelReadCall
		outcome subagentToolOutcome
		trace   []traceItem
	}
	results := make([]result, len(calls))
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Add(1)
		go func(idx int, c parallelReadCall) {
			defer wg.Done()
			var localTrace []traceItem
			var args map[string]any
			if err := json.Unmarshal([]byte(c.tc.Function.Arguments), &args); err != nil || args == nil {
				args = map[string]any{}
			}
			outcome := h.runSubagentTool(ctx, sessionID, tenantID, c.tc, args, c.name, c.agentID, c.skillID, &localTrace)
			results[idx] = result{call: c, outcome: outcome, trace: localTrace}
		}(i, call)
	}
	wg.Wait()

	items := make([]map[string]any, 0, len(results))
	allFailed := true
	for _, res := range results {
		*trace = append(*trace, res.trace...)
		status := "success"
		if len(res.trace) > 0 {
			switch res.trace[0].Outcome {
			case "failure":
				status = "failure"
			case "clarification":
				status = "clarification"
			}
		}
		if status != "failure" {
			allFailed = false
		}
		text := res.outcome.toolResult
		if res.outcome.reply != "" {
			text = res.outcome.reply
		}
		item := map[string]any{"tool": res.call.name, "status": status}
		if json.Valid([]byte(text)) {
			item["result"] = json.RawMessage(text)
		} else {
			item["result"] = text
		}
		items = append(items, item)
	}
	if allFailed {
		return "", true
	}
	encoded, err := json.Marshal(map[string]any{"parallel_results": items})
	if err != nil {
		return subagentUnavailableReply, true
	}
	return string(encoded), false
}
