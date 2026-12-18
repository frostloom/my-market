// Package billing implements the billing A2A subagent.
//
// It owns the workspace billing read tools (balance, consumption, bills,
// models, plans, subscription) and the billing write tools (refund_recharge,
// cancel_subscription and the currently closed recharge/plan write entries).
// Tenant scope comes only from the signed CallerContext workspace id; write
// previews and action state stay inside the subagent and are advanced through
// actions/decide.
package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/frostloom/my-market/pkg/a2a"
	"github.com/frostloom/my-market/services/agent/agent"
	"github.com/frostloom/my-market/services/agent/subagents/actionstate"
)

const (
	AgentID = "billing"

	ToolGetBalance        = "get_balance"
	ToolGetConsumption    = "get_consumption"
	ToolGetRecentBills    = "get_recent_bills"
	ToolListModels        = "list_models"
	ToolListPlans         = "list_plans"
	ToolGetMySubscription = "get_my_subscription"

	ToolRecharge           = "recharge"
	ToolRefundRecharge     = "refund_recharge"
	ToolSubscribePlan      = "subscribe_plan"
	ToolChangePlan         = "change_plan"
	ToolCancelSubscription = "cancel_subscription"

	SkillGetBalance        = "billing.get_balance"
	SkillGetConsumption    = "billing.get_consumption"
	SkillGetRecentBills    = "billing.get_recent_bills"
	SkillListModels        = "billing.list_models"
	SkillListPlans         = "billing.list_plans"
	SkillGetMySubscription = "billing.get_my_subscription"

	SkillRecharge           = "billing.recharge"
	SkillRefundRecharge     = "billing.refund_recharge"
	SkillSubscribePlan      = "billing.subscribe_plan"
	SkillChangePlan         = "billing.change_plan"
	SkillCancelSubscription = "billing.cancel_subscription"

	ArtifactResult       = "billing_result"
	ArtifactConfirmation = "billing_confirmation"
)

type ActionStore = actionstate.Store
type EventRecorder = actionstate.Recorder
type ActionEvent = actionstate.Event

func NewMemoryActionStore() *actionstate.MemoryStore { return actionstate.NewMemoryStore() }

func NewRedisActionStore(rdb *goredis.Client) *actionstate.RedisStore {
	return actionstate.NewRedisStore(rdb, "billing")
}

var emptyInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"properties":           map[string]any{},
}

var recentBillsInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"properties": map[string]any{
		"limit": map[string]any{"type": "number"},
	},
}

var listModelsInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"properties": map[string]any{
		"vendor": map[string]any{"type": "string"},
	},
}

var rechargeInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"amount_money"},
	"properties": map[string]any{
		"amount_money": map[string]any{"type": "number"},
	},
}

var refundInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"properties": map[string]any{
		"order_no":     map[string]any{"type": "string"},
		"amount_money": map[string]any{"type": "number"},
	},
}

var planInputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"properties": map[string]any{
		"plan_name": map[string]any{"type": "string"},
		"plan_id":   map[string]any{"type": "number"},
	},
}

var resultOutputSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"summary"},
	"properties":           map[string]any{"summary": map[string]any{"type": "string"}},
}

var confirmationOutputSchema = map[string]any{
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

type resultOutput struct {
	Summary string `json:"summary"`
}

type confirmationOutput struct {
	Summary           string         `json:"summary"`
	ActionID          string         `json:"action_id"`
	Status            string         `json:"status"`
	ExpiresAt         string         `json:"expires_at"`
	CancelPolicy      string         `json:"cancel_policy"`
	ConfirmationLevel int            `json:"confirmation_level"`
	Irreversible      bool           `json:"irreversible"`
	Args              map[string]any `json:"args"`
}

// Config wires the billing subagent. Zero values use in-memory action storage
// suitable for tests; production passes the shared Redis store and recorder.
type Config struct {
	AdminURL     string
	ControlToken string
	Actions      ActionStore
	Events       EventRecorder
	Now          func() time.Time
}

type Option func(*Config)

func WithControlToken(token string) Option {
	return func(cfg *Config) { cfg.ControlToken = token }
}

func WithActionStore(store ActionStore) Option {
	return func(cfg *Config) { cfg.Actions = store }
}

func WithEventRecorder(recorder EventRecorder) Option {
	return func(cfg *Config) { cfg.Events = recorder }
}

func WithNow(now func() time.Time) Option {
	return func(cfg *Config) { cfg.Now = now }
}

type Service struct {
	tools   *agent.Toolbox
	actions ActionStore
	events  EventRecorder
	now     func() time.Time
}

func NewService(adminURL string) (*Service, error) {
	return NewServiceWithOptions(adminURL)
}

func NewServiceWithOptions(adminURL string, opts ...Option) (*Service, error) {
	cfg := Config{AdminURL: adminURL}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return NewServiceWithConfig(cfg)
}

func NewServiceWithConfig(cfg Config) (*Service, error) {
	base := strings.TrimSpace(cfg.AdminURL)
	if base == "" {
		return nil, errors.New("billing subagent: BILLING_ADMIN_ADDR is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	actions := cfg.Actions
	if actions == nil {
		actions = NewMemoryActionStore()
	}
	return &Service{
		tools:   agent.NewToolbox(agent.NewAdminClientWithToken(base, cfg.ControlToken)),
		actions: actions,
		events:  cfg.Events,
		now:     now,
	}, nil
}

// Card returns the Agent Card for the billing subagent.
func (s *Service) Card(baseURL string) a2a.AgentCard {
	return a2a.AgentCard{
		ProtocolVersion: a2a.ProtocolVersion,
		ID:              AgentID,
		Name:            AgentID,
		Description:     "查询当前工作区的计费信息，并预览、确认退款与套餐退订操作",
		Version:         "1.0.0",
		URL:             baseURL,
		Skills: []a2a.Skill{
			readSkill(SkillGetBalance, ToolGetBalance, "查询当前现金余额及账本余额（元）；不提供 token 数或可调用次数", "余额查询", "正在查询余额", emptyInputSchema),
			readSkill(SkillGetConsumption, ToolGetConsumption, "查询近 7 天逐日扣费金额及合计（元）", "消耗查询", "正在查询消耗", emptyInputSchema),
			readSkill(SkillGetRecentBills, ToolGetRecentBills, "查询最近消费明细，默认 3 笔，最多 10 笔", "账单查询", "正在查询账单", recentBillsInputSchema),
			readSkill(SkillListModels, ToolListModels, "查询模型商城商品目录与单价", "模型目录", "正在查询模型目录", listModelsInputSchema),
			readSkill(SkillListPlans, ToolListPlans, "查询套餐目录，包含价格、计费周期和金额权益", "套餐目录", "正在查询套餐", emptyInputSchema),
			readSkill(SkillGetMySubscription, ToolGetMySubscription, "查询当前已订购的套餐及权益", "订阅查询", "正在查询订阅", emptyInputSchema),
			writeSkill(SkillRecharge, ToolRecharge, "充值入口当前关闭", "账户充值", "正在准备账户充值", rechargeInputSchema, 1, false),
			writeSkill(SkillRefundRecharge, ToolRefundRecharge, "按充值订单号或金额退款；需要用户确认与二次确认", "账户退款", "正在准备账户退款", refundInputSchema, 2, true),
			writeSkill(SkillSubscribePlan, ToolSubscribePlan, "月卡开通当前关闭", "开通套餐", "正在准备开通套餐", planInputSchema, 1, false),
			writeSkill(SkillChangePlan, ToolChangePlan, "套餐变更当前关闭", "变更套餐", "正在准备变更套餐", planInputSchema, 1, false),
			writeSkill(SkillCancelSubscription, ToolCancelSubscription, "退订当前定期订阅，仅取消下期续费", "退订套餐", "正在准备退订套餐", emptyInputSchema, 1, false),
		},
	}
}

func readSkill(id, tool, description, displayName, runningLabel string, inputSchema map[string]any) a2a.Skill {
	return a2a.Skill{
		ID:                id,
		Name:              tool,
		Description:       description,
		DisplayName:       displayName,
		RunningLabel:      runningLabel,
		InputSchema:       inputSchema,
		OutputSchema:      resultOutputSchema,
		NeedsReasoning:    false,
		CancelPolicy:      "cancellable",
		ConfirmationLevel: 1,
		ReplacesLocalTool: tool,
	}
}

func writeSkill(id, tool, description, displayName, runningLabel string, inputSchema map[string]any, level int, irreversible bool) a2a.Skill {
	return a2a.Skill{
		ID:                id,
		Name:              tool,
		Description:       description,
		DisplayName:       displayName,
		RunningLabel:      runningLabel,
		InputSchema:       inputSchema,
		OutputSchema:      confirmationOutputSchema,
		NeedsReasoning:    false,
		CancelPolicy:      cancelPolicyBeforeExecute,
		ConfirmationLevel: level,
		ReplacesLocalTool: tool,
	}
}

// SkillHandlers returns the A2A skill handler map for every billing skill.
func (s *Service) SkillHandlers() map[string]a2a.SkillHandler {
	return map[string]a2a.SkillHandler{
		SkillGetBalance:         s.handleRead(ToolGetBalance),
		SkillGetConsumption:     s.handleRead(ToolGetConsumption),
		SkillGetRecentBills:     s.handleRead(ToolGetRecentBills),
		SkillListModels:         s.handleRead(ToolListModels),
		SkillListPlans:          s.handleRead(ToolListPlans),
		SkillGetMySubscription:  s.handleRead(ToolGetMySubscription),
		SkillRecharge:           s.handleWrite(SkillRecharge, ToolRecharge),
		SkillRefundRecharge:     s.handleWrite(SkillRefundRecharge, ToolRefundRecharge),
		SkillSubscribePlan:      s.handleWrite(SkillSubscribePlan, ToolSubscribePlan),
		SkillChangePlan:         s.handleWrite(SkillChangePlan, ToolChangePlan),
		SkillCancelSubscription: s.handleWrite(SkillCancelSubscription, ToolCancelSubscription),
	}
}

func (s *Service) handleRead(tool string) a2a.SkillHandler {
	return func(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
		if s == nil || s.tools == nil {
			return a2a.SkillResult{}, errors.New("计费子 Agent 未配置")
		}
		tenantID, failure := callerTenant(req)
		if failure != nil {
			return *failure, nil
		}
		args, err := decodeArgs(req.Input)
		if err != nil {
			return userFailure("参数格式不正确")
		}
		result, err := s.tools.Run(ctx, tool, args, tenantID, "")
		if err != nil {
			return userFailure(err.Error())
		}
		return resultArtifact(result)
	}
}

func (s *Service) handleWrite(skillID, tool string) a2a.SkillHandler {
	return func(ctx context.Context, req a2a.SkillRequest) (a2a.SkillResult, error) {
		if s == nil || s.tools == nil {
			return a2a.SkillResult{}, errors.New("计费子 Agent 未配置")
		}
		tenantID, failure := callerTenant(req)
		if failure != nil {
			return *failure, nil
		}
		args, err := decodeArgs(req.Input)
		if err != nil {
			return userFailure("参数格式不正确")
		}
		preview, err := s.tools.Preview(ctx, tool, args, tenantID)
		if err != nil {
			return userFailure(err.Error())
		}
		return s.createPendingAction(ctx, req, skillID, tool, args, preview)
	}
}

func callerTenant(req a2a.SkillRequest) (uint64, *a2a.SkillResult) {
	if req.Caller.WorkspaceID == 0 {
		failure := a2a.SkillResult{
			State:         a2a.TaskFailed,
			StatusMessage: "当前会话缺少工作区，无法访问计费信息",
			Error: &a2a.TaskError{
				Code:    a2a.TaskErrorCodeUserFacing,
				Message: "当前会话缺少工作区，无法访问计费信息",
			},
		}
		return 0, &failure
	}
	return req.Caller.WorkspaceID, nil
}

func decodeArgs(raw json.RawMessage) (map[string]any, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, nil
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	if args == nil {
		return nil, errors.New("input must be an object")
	}
	return args, nil
}

func resultArtifact(summary string) (a2a.SkillResult, error) {
	data, err := json.Marshal(resultOutput{Summary: summary})
	if err != nil {
		return a2a.SkillResult{}, fmt.Errorf("encode billing result: %w", err)
	}
	return a2a.SkillResult{
		State: a2a.TaskCompleted,
		Artifacts: []a2a.Artifact{{
			Name:     ArtifactResult,
			MIMEType: "application/json",
			Data:     data,
		}},
	}, nil
}

func userFailure(message string) (a2a.SkillResult, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		message = "操作没有完成，请稍后重试。"
	}
	return a2a.SkillResult{
		State:         a2a.TaskFailed,
		StatusMessage: message,
		Error: &a2a.TaskError{
			Code:    a2a.TaskErrorCodeUserFacing,
			Message: message,
		},
	}, nil
}
