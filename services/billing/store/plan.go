// M7 自服务领域：套餐 / 订阅 / 充值 / 入账流水 / AI 会话与审计。
//
// 话费式计费模型（与用户确认的口径）：
//   - 一次性套餐（当前已订购）：买断，不可退、不可退订、不可改。
//   - 定期自动订阅：每周期扣费并授予额度；退订 = 当期不退、只取消下期续费；
//     改套餐 = 下期生效（运营商口径）。
//   - 充值（话费式）：可退，退款量 = min(订单额度, 当前余额)，绝不退成负。
//
// 入账流水 topups 是正余额的权威账本（Redis balance 仍是投影）。
// 幂等锚点：topups(ref_type, ref_id) 唯一索引 —— 重试/并发下只入账一次，
// 与 bills.uk_request_phase 同理。账本行是提交点，Redis 仅在插入成功后更新。
package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/frostloom/my-market/pkg/quota"
)

// ---------- 状态常量 ----------

const (
	PlanTypeOneTime   = "one_time"  // 一次性买断
	PlanTypeRecurring = "recurring" // 定期自动订阅

	SubActive    = "active"    // 生效中
	SubCancelled = "cancelled" // 已退订（本期用到 cycle_end，不续费）
	SubExpired   = "expired"   // 到期未续

	RechargePending   = "pending_payment"
	RechargePaid      = "paid"
	RechargeRefunded  = "refunded"
	RechargeCancelled = "cancelled"

	TopupRecharge     = "recharge"
	TopupSubscription = "subscription"
	TopupRefund       = "refund"
)

// ---------- 表模型（AutoMigrate 与 scripts/schema.sql 保持一致） ----------

// Plan 套餐目录（M9 起 GPT Plus 式）：月费 + 每模型档次每窗口的 token 用量额度（滚动刷新）。
// 订阅买的是「额度资格」而非钱：额度内使用不走余额；超限等待窗口刷新。one_time 不再售出（代码保留）。
type Plan struct {
	ID              uint64 `gorm:"primaryKey"`
	Name            string `gorm:"size:64;not null;uniqueIndex:uk_name"`
	PlanType        string `gorm:"size:16;not null"`   // recurring（目录只种定期订阅）
	PriceMoney      int64  `gorm:"not null"`           // 月费（元，模拟价）
	ValidityDays    int    `gorm:"not null"`           // 计费周期天数（续费/改套餐周期）
	RefreshHours    int    `gorm:"not null;default:5"` // 额度滚动窗口小时数（每 N 小时刷新，未用不累积）
	WindowQuotaCent int64  `gorm:"not null;default:0" json:"WindowQuotaCent,omitempty"`
	WeekQuotaCent   int64  `gorm:"not null;default:0" json:"WeekQuotaCent,omitempty"`
	CycleQuotaCent  int64  `gorm:"not null;default:0" json:"CycleQuotaCent,omitempty"`
	AllowedModels   string `gorm:"type:text"`          // JSON model_id array; empty/[] retains legacy unrestricted rights.
	TierQuota       string `gorm:"type:json;not null"` // 每窗口每档次 token 额度 {"轻量":2000000,...}
	Status          int8   `gorm:"not null;default:0"` // 0=active 1=disabled
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// ModelScope parses persisted terms strictly: malformed scopes must never become cash fallback.
func (p *Plan) ModelScope() ([]string, error) {
	if p.AllowedModels == "" {
		return nil, nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(p.AllowedModels), &ids); err != nil || ids == nil || len(ids) > 100 {
		return nil, errors.New("套餐适用模型必须为最多 100 项的 JSON 数组")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || id == "*" || strings.TrimSpace(id) != id || len([]rune(id)) > 64 || seen[id] {
			return nil, errors.New("套餐适用模型不能为空、重复或包含通配符")
		}
		seen[id] = true
	}
	sort.Strings(ids)
	return ids, nil
}

func (p *Plan) allowsModel(modelID string) (bool, error) {
	ids, err := p.ModelScope()
	if err != nil {
		return false, err
	}
	if len(ids) == 0 {
		return true, nil
	}
	for _, id := range ids {
		if id == modelID {
			return true, nil
		}
	}
	return false, nil
}

// TierQuotaMap 解析 tier_quota JSON 为 map[tier]token；坏 JSON/空返回空 map。
func (p *Plan) TierQuotaMap() map[string]int64 {
	if p == nil || p.TierQuota == "" {
		return nil
	}
	out := map[string]int64{}
	if err := json.Unmarshal([]byte(p.TierQuota), &out); err != nil {
		return nil
	}
	return out
}

// TierQuotaFor 某档次的每窗口 token 额度；未配置返回 0（该档次不可用）。
func (p *Plan) TierQuotaFor(tier string) int64 {
	return p.TierQuotaMap()[tier]
}

// Subscription 订阅记录。one_time 每笔购买一行（允许多条）；recurring 每租户至多一条 active。
type Subscription struct {
	ID            uint64     `gorm:"primaryKey"`
	TenantID      uint64     `gorm:"not null;index:idx_sub_tenant_status,priority:1"`
	PlanID        uint64     `gorm:"not null"`
	PlanType      string     `gorm:"size:16;not null"`
	Status        string     `gorm:"size:16;not null;index:idx_sub_tenant_status,priority:2"` // active/cancelled/expired
	CycleStart    *time.Time // recurring 本期起止；one_time 为 null
	CycleEnd      *time.Time
	AutoRenew     bool    `gorm:"not null;default:false"`
	CycleNum      int     `gorm:"not null;default:1"` // 已续期数（topup ref 用）
	QuotaGranted  int64   `gorm:"not null"`           // 累计授予额度
	PendingPlanID *uint64 // 改套餐：下期生效
	CancelledAt   *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// RechargeOrder 充值订单。order_no 唯一 = 幂等锚点（类比 request_id）。
type RechargeOrder struct {
	ID          uint64 `gorm:"primaryKey"`
	TenantID    uint64 `gorm:"not null;index:idx_ro_tenant_status,priority:1"`
	OrderNo     string `gorm:"size:64;not null;uniqueIndex:uk_order_no"`
	AmountMoney int64  `gorm:"not null"`                                               // wire 层金额（元，整数收）
	AmountCent  int64  `gorm:"not null"`                                               // 入账金额（分）= AmountMoney × 100
	Status      string `gorm:"size:16;not null;index:idx_ro_tenant_status,priority:2"` // pending_payment/paid/refunded/cancelled
	PaidAt      *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Topup 入账流水（正余额权威账本）。(ref_type, ref_id) 唯一 = 只入账一次。
type Topup struct {
	ID            uint64    `gorm:"primaryKey"`
	TenantID      uint64    `gorm:"not null;index:idx_tp_tenant_created,priority:1"`
	Source        string    `gorm:"size:16;not null"` // recharge/subscription/refund
	Amount        int64     `gorm:"not null"`         // 正=入账，负=退款
	RequestedCent *int64    // 按金额退款的原始请求；旧记录为 nil
	RefType       string    `gorm:"size:32;not null;uniqueIndex:uk_topup_ref,priority:1"`
	RefID         string    `gorm:"size:64;not null;uniqueIndex:uk_topup_ref,priority:2"`
	CreatedAt     time.Time `gorm:"index:idx_tp_tenant_created,priority:2"`
}

// AgentSession AI 客服会话（持久记录；热态 history 在 Redis）。
type AgentSession struct {
	ID             uint64 `gorm:"primaryKey"`
	SessionID      string `gorm:"size:64;not null;uniqueIndex:uk_session"`
	TenantID       uint64 `gorm:"not null"`
	APIKeyID       uint64 `gorm:"not null"`
	ActorSubjectID string `gorm:"size:64;not null;default:''"`
	CreatedAt      time.Time
	LastActiveAt   time.Time
}

// AgentAuditLog AI 客服每笔工具执行的审计轨迹。
// TableName 固定为 agent_audit_log：gorm 默认会复数成 agent_audit_logs，
// 与 scripts/schema.sql 的 DDL 不一致会导致生产建表分叉。
type AgentAuditLog struct {
	ID             uint64    `gorm:"primaryKey;index:idx_audit_actor_id,priority:2"`
	SessionID      string    `gorm:"size:64;not null;index:idx_audit_session"`
	TenantID       uint64    `gorm:"not null;index:idx_audit_tenant_created,priority:1"`
	ActorSubjectID string    `gorm:"size:64;not null;default:'';index:idx_audit_actor_id,priority:1"`
	Tool           string    `gorm:"size:32;not null"`
	Args           string    `gorm:"type:text"` // 参数 JSON
	Confirmed      bool      `gorm:"not null"`  // 写操作是否经过用户确认
	Preview        string    `gorm:"size:255"`  // 确认时展示的预览文案
	Result         string    `gorm:"type:text"` // 执行结果 JSON/错误
	Outcome        string    `gorm:"size:16;not null;default:''"`
	Guard          string    `gorm:"type:text"` // P3 Jev 安全决策 JSON（拦截原因等，可空）
	CreatedAt      time.Time `gorm:"index:idx_audit_tenant_created,priority:2"`
}

func (AgentAuditLog) TableName() string { return "agent_audit_log" }

// ---------- 查询 ----------

// LedgerBalance 账本口径余额（唯一权威公式）：
//
//	balance = initial_quota + Σ(topups.amount) − Σ(pending reserve.pre) − Σ(settled settle.actual)
//
// M7 起 topups 是正余额来源；Redis 只是该值的投影。seed 与 loadtest 的断言沿用此公式。
func LedgerBalance(ctx context.Context, db *gorm.DB, tenantID uint64) (int64, error) {
	var topups, pendingPre, settledActual, initial int64
	if err := db.WithContext(ctx).Model(&Topup{}).
		Where("tenant_id = ?", tenantID).
		Select("COALESCE(SUM(amount),0)").Scan(&topups).Error; err != nil {
		return 0, err
	}
	if err := db.WithContext(ctx).Model(&Bill{}).
		Where("tenant_id = ? AND phase = ? AND status = ?", tenantID, PhaseReserve, StatusPending).
		Select("COALESCE(SUM(pre_quota),0)").Scan(&pendingPre).Error; err != nil {
		return 0, err
	}
	if err := db.WithContext(ctx).Model(&Bill{}).
		Where("tenant_id = ? AND phase = ? AND status = ?", tenantID, PhaseSettle, StatusSettled).
		Select("COALESCE(SUM(actual_quota),0)").Scan(&settledActual).Error; err != nil {
		return 0, err
	}
	if err := db.WithContext(ctx).Model(&Tenant{}).
		Where("id = ?", tenantID).
		Select("initial_quota").Scan(&initial).Error; err != nil {
		return 0, err
	}
	return checkedLedgerBalance(initial, topups, pendingPre, settledActual)
}

// Intermediate sums may exceed int64 even when the final balance fits.
func checkedLedgerBalance(initial, topups, pending, settled int64) (int64, error) {
	var result, value big.Int
	result.SetInt64(initial)
	result.Add(&result, value.SetInt64(topups))
	result.Sub(&result, value.SetInt64(pending))
	result.Sub(&result, value.SetInt64(settled))
	if !result.IsInt64() {
		return 0, fmt.Errorf("ledger balance exceeds integer range")
	}
	return result.Int64(), nil
}

// ListPlans 套餐目录（全部，含下架，供 admin 管理）。
func (s *Store) ListPlans(ctx context.Context) ([]Plan, error) {
	rows := make([]Plan, 0)
	err := s.db.WithContext(ctx).Order("id ASC").Find(&rows).Error
	return rows, err
}

// GetPlan 按 id 取套餐。
func (s *Store) GetPlan(ctx context.Context, id uint64) (*Plan, error) {
	var p Plan
	err := s.db.WithContext(ctx).First(&p, id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// GetActiveSubscription 当前生效中的订阅（展示口径）：优先仍有本期权益的定期订阅，
// 否则最近一次的一次性购买。
func (s *Store) GetActiveSubscription(ctx context.Context, tenantID uint64) (*Subscription, error) {
	sub, err := s.getEntitledRecurring(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if sub != nil {
		return sub, nil
	}
	var last Subscription
	err = s.db.WithContext(ctx).
		Where("tenant_id = ? AND status = ? AND plan_type = ?", tenantID, SubActive, PlanTypeOneTime).
		Order("id DESC").First(&last).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &last, nil
}

// GetActiveRecurring 生效中的定期订阅（每租户至多一条）——退订/改套餐的判定对象，不包含已停止续费的本期权益。
func (s *Store) GetActiveRecurring(ctx context.Context, tenantID uint64) (*Subscription, error) {
	var sub Subscription
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND status = ? AND plan_type = ?", tenantID, SubActive, PlanTypeRecurring).
		First(&sub).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sub, nil
}

// ListSubscriptions 租户全部订阅记录（展示用，倒序）。
func (s *Store) ListSubscriptions(ctx context.Context, tenantID uint64, limit int) ([]Subscription, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var rows []Subscription
	err := s.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Order("id DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// ListTopups 租户入账流水（倒序）。
func (s *Store) ListTopups(ctx context.Context, tenantID uint64, limit int) ([]Topup, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows := make([]Topup, 0)
	err := s.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Order("id DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// ListRechargeOrders 充值订单（倒序）。tenantID=0 返回全部租户（admin 卖方视角）。
func (s *Store) ListRechargeOrders(ctx context.Context, tenantID uint64, limit int) ([]RechargeOrder, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := s.db.WithContext(ctx)
	if tenantID > 0 {
		q = q.Where("tenant_id = ?", tenantID)
	}
	var rows []RechargeOrder
	err := q.Order("id DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// MeView 用户自助页 / AI 客服「查一下」一次拉取的数据。金额单位分（=元/100）。
type MeView struct {
	MoneyAllowance     []MoneyAllowance `json:"money_allowance,omitempty"`
	Balance            int64            `json:"balance"`                 // 实时可用（Redis 投影，分）
	BalanceCent        int64            `json:"balance_cent"`            // 同上，显式声明单位为分（展示端 /100 显示元）
	LedgerBalance      int64            `json:"ledger_balance"`          // 账本口径（权威，分）
	Consistent         bool             `json:"consistent"`              // 两者是否一致
	Subscription       *Subscription    `json:"subscription"`            // 生效中的定期订阅（可空）
	Allowance          []TierRemain     `json:"allowance,omitempty"`     // 订阅各档次每窗口剩余额度（token，活跃订阅才非空）
	RefreshHours       int              `json:"refresh_hours,omitempty"` // 额度滚动窗口小时数（活跃订阅套餐的；展示「每 N 小时刷新」）
	Plans              []Plan           `json:"plans"`                   // 套餐目录
	Consumption        []DayStat        `json:"consumption"`             // 近 7 天消耗（分/日）
	ConsumptionByModel []ModelStat      `json:"consumption_by_model"`    // 近 7 天按模型消耗
	Topups             []Topup          `json:"topups"`                  // 最近入账流水
}

// MeOverview 用户视角总览（portal /portal/me 与 agent 读工具共用）。
func (s *Store) MeOverview(ctx context.Context, tenantID uint64) (*MeView, error) {
	locked, release, err := s.lockCash(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	return locked.meOverviewCash(locked.cashSQLContext(), tenantID)
}

func (s *Store) meOverviewCash(ctx context.Context, tenantID uint64) (*MeView, error) {
	bal, err := s.getBalance(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	ledger, err := LedgerBalance(ctx, s.db, tenantID)
	if err != nil {
		return nil, err
	}
	// 批量落账窗口内（该租户账本列缺增量或 flush 进行中）Redis 是权威——
	// 一致性比对与重建都跳过（窗口防御口径同 requireCashMatch，但其用更宽
	// 的 behind()：open>0 即跳过；此处用 behindColumn 只看列滞后，已落列
	// 未 settle 的在途单不阻塞比对），直接以 Redis 活值作答；否则会把已扣
	// 未落账的钱「查」回来（审查 H1）。
	if bal != ledger && !(s.batch != nil && s.batch.behindColumn(tenantID)) {
		if _, err = s.RebuildBalance(ctx, tenantID); err != nil {
			return nil, fmt.Errorf("账单不一致，已暂停：%w", err)
		}
		bal, err = s.getBalance(ctx, tenantID)
		if err != nil {
			return nil, err
		}
		ledger, err = LedgerBalance(ctx, s.db, tenantID)
		if err != nil {
			return nil, err
		}
		if bal != ledger {
			return nil, fmt.Errorf("账单不一致，已暂停查询：可用 %d，账本 %d", bal, ledger)
		}
	}
	sub, err := s.GetActiveSubscription(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("subscription lookup: %w", err)
	}
	plans, err := s.ListPlans(ctx)
	if err != nil {
		return nil, err
	}
	cons, err := s.ConsumptionStats(ctx, tenantID, 7)
	if err != nil {
		return nil, err
	}
	byModel, err := s.ConsumptionByModel(ctx, tenantID, 7)
	if err != nil {
		return nil, err
	}
	topups, err := s.ListTopups(ctx, tenantID, 20)
	if err != nil {
		return nil, err
	}
	allowance, err := s.SubscriptionAllowance(ctx, sub)
	if err != nil {
		return nil, err
	}
	moneyAllowance, err := s.SubscriptionMoneyAllowance(ctx, sub)
	if err != nil {
		return nil, err
	}
	refreshHours := 0
	if sub != nil {
		if p, _ := s.GetPlan(ctx, sub.PlanID); p != nil {
			refreshHours = p.RefreshHours
		}
	}
	return &MeView{
		Balance: bal, BalanceCent: bal, LedgerBalance: ledger, Consistent: bal == ledger,
		Subscription: sub, MoneyAllowance: moneyAllowance, Allowance: allowance, RefreshHours: refreshHours, Plans: plans,
		Consumption: cons, ConsumptionByModel: byModel, Topups: topups,
	}, nil
}

// TierRemain 某档次的每窗口额度余量（token）。quota=窗口额度，consumed=窗口已用，remaining=剩余。
type TierRemain struct {
	Tier      string `json:"tier"`
	Quota     int64  `json:"quota"`
	Consumed  int64  `json:"consumed"`
	Remaining int64  `json:"remaining"`
}

// SubscriptionAllowance 活跃订阅的各档次剩余额度（token）。滚动窗口：消费从账单实时推导，
// 未用不累积；窗口滑过即恢复（GPT Plus 式）。非定期订阅/无订阅返回 nil。
func (s *Store) SubscriptionAllowance(ctx context.Context, sub *Subscription) ([]TierRemain, error) {
	if sub == nil || sub.PlanType != PlanTypeRecurring {
		return nil, nil
	}
	p, err := s.GetPlan(ctx, sub.PlanID)
	if err != nil {
		return nil, err
	}
	if p == nil || p.Status != 0 {
		return nil, nil
	}
	qm := p.TierQuotaMap()
	if len(qm) == 0 {
		return nil, nil
	}
	consumed, err := s.subscriptionConsumed(ctx, sub.TenantID, p.RefreshHours)
	if err != nil {
		return nil, err
	}
	out := make([]TierRemain, 0, len(qm))
	for tier, q := range qm {
		c := consumed[tier]
		remain := q - c
		if remain < 0 {
			remain = 0
		}
		out = append(out, TierRemain{Tier: tier, Quota: q, Consumed: c, Remaining: remain})
	}
	sort.Slice(out, func(i, j int) bool { return tierRank(out[i].Tier) < tierRank(out[j].Tier) })
	return out, nil
}

// subscriptionConsumed 滚动窗口内（最近 refreshHours 小时）按档次的订阅额度消费（token）。
// 只统计 funding=subscription 的 reserve 行（status pending/settled；reversed 不占额度）。
// 未上报的 pending 消耗预占估算；上报后使用实际 token，reversed 不占额度。
func (s *Store) subscriptionConsumed(ctx context.Context, tenantID uint64, refreshHours int) (map[string]int64, error) {
	if refreshHours <= 0 {
		refreshHours = 5
	}
	since := time.Now().Add(-time.Duration(refreshHours) * time.Hour)
	type row struct {
		Model        string
		ReservedTier *string
		Consumed     int64
		Unknown      int64
	}
	// 只统计 reserve 行（token 由 ReportUsage 写入）：settle 镜像行也带 token，
	// 若不加 phase 过滤会把同一次用量算两遍。
	var rows []row
	err := s.db.WithContext(ctx).Model(&Bill{}).
		Where("tenant_id = ? AND phase = ? AND funding = ? AND status IN (?, ?) AND (created_at >= ? OR (status = ? AND usage_reported_at IS NULL))",
			tenantID, PhaseReserve, FundingSubscription, StatusPending, StatusSettled, since, StatusPending).
		Select("model, reserved_tier, COALESCE(SUM(CASE WHEN usage_reported_at IS NULL THEN COALESCE(reserved_tokens,0) ELSE COALESCE(prompt_tokens,0)+COALESCE(completion_tokens,0) END),0) AS consumed, SUM(CASE WHEN (usage_reported_at IS NULL AND reserved_tokens IS NULL) OR (usage_reported_at IS NOT NULL AND (prompt_tokens IS NULL OR completion_tokens IS NULL)) THEN 1 ELSE 0 END) AS unknown").
		Group("model, reserved_tier").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	tierOf := map[string]string{}
	consumed := map[string]int64{}
	// Materialize before model lookups: cash operations share one pinned session.
	for _, r := range rows {
		if r.Unknown > 0 {
			return nil, fmt.Errorf("subscription has unresolved legacy reservation")
		}
		tier := ""
		if r.ReservedTier != nil {
			tier = *r.ReservedTier
		} else if cached, ok := tierOf[r.Model]; ok {
			tier = cached
		} else {
			m, err := s.GetModelByModelID(ctx, r.Model)
			if err != nil {
				return nil, err
			}
			if m == nil {
				return nil, fmt.Errorf("subscription reservation model unavailable")
			}
			tier = TierFromTags(m.TagsList())
			tierOf[r.Model] = tier
		}
		if tier == "" {
			return nil, fmt.Errorf("subscription reservation tier unavailable")
		}
		consumed[tier] += r.Consumed
	}
	return consumed, nil
}

// tierRank 档次在目录中的排序权重（旗舰=0 … 免费=6），用于稳定展示。
func tierRank(tier string) int {
	for i, t := range tierOrder {
		if t == tier {
			return i
		}
	}
	return len(tierOrder)
}

// DayStat 单日消耗（面板柱状）。Tokens 单位为分。
type DayStat struct {
	Day    string `json:"day"`
	Tokens int64  `json:"tokens"`
}

// ModelStat 买家按模型消耗视图：近 N 天某模型调用几次、用了多少 token、花了多少分。
type ModelStat struct {
	Model        string `json:"model"`            // 目录 model_id
	Vendor       string `json:"vendor,omitempty"` // 厂商（JOIN models）
	InputTokens  int64  `json:"input_tokens"`     // prompt token
	OutputTokens int64  `json:"output_tokens"`    // completion token
	CostCent     int64  `json:"cost_cent"`        // 实际消耗金额（分）
	Calls        int64  `json:"calls"`            // 调用次数
}

// consumptionRange uses the same bounded calendar days for every usage view.
func consumptionRange(days int) (time.Time, int) {
	if days <= 0 {
		days = 7
	}
	if days > 90 {
		days = 90
	}
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return today.AddDate(0, 0, 1-days), days
}

// ConsumptionByModel 近 days 天按模型分组消耗（settle.actual 求和，JOIN 目录取厂商）。
func (s *Store) ConsumptionByModel(ctx context.Context, tenantID uint64, days int) ([]ModelStat, error) {
	since, _ := consumptionRange(days)
	rows, err := s.db.WithContext(ctx).Model(&Bill{}).
		Select("bills.model, models.vendor, COALESCE(SUM(bills.actual_quota),0) AS cost_cent, "+
			"COALESCE(SUM(bills.prompt_tokens),0) AS input_tokens, COALESCE(SUM(bills.completion_tokens),0) AS output_tokens, COUNT(*) AS calls").
		Joins("LEFT JOIN models ON models.model_id = bills.model").
		Where("bills.tenant_id = ? AND bills.phase = ? AND bills.status = ? AND bills.created_at >= ?",
			tenantID, PhaseSettle, StatusSettled, since).
		Group("bills.model, models.vendor").
		Order("cost_cent DESC").
		Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ModelStat, 0)
	for rows.Next() {
		var r ModelStat
		if err := rows.Scan(&r.Model, &r.Vendor, &r.CostCent, &r.InputTokens, &r.OutputTokens, &r.Calls); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ConsumptionStats 近 days 天每日结算消耗（settle.actual 求和，缺失日补 0）。
func (s *Store) ConsumptionStats(ctx context.Context, tenantID uint64, days int) ([]DayStat, error) {
	since, days := consumptionRange(days)
	type row struct {
		Day    string
		Tokens int64
	}
	rows, err := s.db.WithContext(ctx).Model(&Bill{}).
		Where("tenant_id = ? AND phase = ? AND status = ? AND created_at >= ?",
			tenantID, PhaseSettle, StatusSettled, since).
		Select("DATE_FORMAT(created_at, '%Y-%m-%d') AS day, COALESCE(SUM(actual_quota),0) AS tokens").
		Group("day").Order("day ASC").Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byDay := map[string]int64{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.Day, &r.Tokens); err != nil {
			return nil, err
		}
		byDay[r.Day] = r.Tokens
	}
	// 补齐缺失天
	out := make([]DayStat, 0, days)
	for i := days - 1; i >= 0; i-- {
		d := since.AddDate(0, 0, days-1-i).Format("2006-01-02")
		out = append(out, DayStat{Day: d, Tokens: byDay[d]})
	}
	return out, nil
}

// ---------- 充值 ----------

// CreateRechargeOrder 建充值订单（pending_payment）。idemKey 非空时作 order_no（幂等锚点），
// 重复 idemKey 返回已有订单。
func (s *Store) CreateRechargeOrder(ctx context.Context, tenantID uint64, amountMoney int64, idemKey string) (*RechargeOrder, error) {
	if amountMoney <= 0 {
		return nil, fmt.Errorf("充值金额必须 > 0")
	}
	if amountMoney > quota.MaxCashLua/quota.CentPerYuan {
		return nil, fmt.Errorf("充值金额超出安全范围")
	}
	orderNo := idemKey
	if orderNo == "" {
		orderNo = newOrderNo()
	}
	o := &RechargeOrder{
		TenantID: tenantID, OrderNo: orderNo,
		AmountMoney: amountMoney, AmountCent: amountMoney * quota.CentPerYuan,
		Status: RechargePending, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := s.db.WithContext(ctx).Create(o).Error; err != nil {
		if isDupKey(err) {
			existing, lookupErr := s.rechargeByOrderNo(ctx, orderNo)
			if lookupErr != nil {
				return nil, lookupErr
			}
			if existing == nil || existing.TenantID != tenantID || existing.AmountMoney != amountMoney || existing.AmountCent != o.AmountCent {
				return nil, fmt.Errorf("充值幂等键冲突")
			}
			return existing, nil
		}
		return nil, err
	}
	return o, nil
}

// PayRecharge 模拟支付：pending_payment → paid，并把额度入账（topup 行幂等）。
func (s *Store) PayRecharge(ctx context.Context, orderNo string) (*RechargeOrder, error) {
	o, err := s.rechargeByOrderNo(ctx, orderNo)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, fmt.Errorf("充值订单不存在: %s", orderNo)
	}
	locked, release, err := s.lockCash(ctx, o.TenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	return locked.payRechargeCash(locked.cashSQLContext(), orderNo)
}

func (s *Store) payRechargeCash(ctx context.Context, orderNo string) (*RechargeOrder, error) {
	o, err := s.rechargeByOrderNo(ctx, orderNo)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, fmt.Errorf("充值订单不存在: %s", orderNo)
	}
	if o.Status == RechargePaid {
		if err := s.requireCashMatch(ctx, o.TenantID); err != nil {
			return nil, fmt.Errorf("订单已支付，但余额投影未能对齐：%w", err)
		}
		// 重放同样补应用投影（topup 标记保证已应用过的不再动账）。
		if _, err := s.applyTopupProjection(ctx, o.TenantID, TopupRecharge, o.OrderNo, -o.AmountCent); err != nil {
			return nil, fmt.Errorf("订单已支付，余额投影刷新失败：%w", err)
		}
		return o, nil
	}
	if o.Status != RechargePending {
		return nil, fmt.Errorf("订单 %s 状态 %s，不可支付", orderNo, o.Status)
	}
	if o.AmountMoney <= 0 || o.AmountMoney > quota.MaxCashLua/quota.CentPerYuan || o.AmountCent != o.AmountMoney*quota.CentPerYuan {
		return nil, fmt.Errorf("订单金额超出安全范围")
	}
	if err := s.requireCashMatch(ctx, o.TenantID); err != nil {
		return nil, err
	}
	bal, err := LedgerBalance(ctx, s.db, o.TenantID)
	if err != nil {
		return nil, err
	}
	if bal < 0 || bal > quota.MaxCashLua-o.AmountCent {
		return nil, fmt.Errorf("充值后余额超出安全范围")
	}
	if err := s.cashMutationAllowed(); err != nil {
		return nil, err
	}
	paidAt := time.Now()
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inserted, err := insertTopup(tx, &Topup{TenantID: o.TenantID, Source: TopupRecharge, Amount: o.AmountCent, RefType: TopupRecharge, RefID: o.OrderNo, CreatedAt: paidAt})
		if err != nil {
			return err
		}
		if !inserted {
			return fmt.Errorf("充值流水幂等键冲突")
		}
		if err := addLedgerBalance(tx, o.TenantID, o.AmountCent); err != nil {
			return err
		}
		res := tx.Model(&RechargeOrder{}).Where("id = ? AND status = ?", o.ID, RechargePending).
			Updates(map[string]any{"status": RechargePaid, "paid_at": paidAt})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("订单 %s 状态已变化，未入账", o.OrderNo)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	o.Status = RechargePaid
	o.PaidAt = &paidAt
	if err := s.requireCashMatch(ctx, o.TenantID); err != nil {
		return nil, fmt.Errorf("订单已支付入账，余额投影待恢复，请使用同一订单重试：%w", err)
	}
	// 与 Credit 同因：批量模式下 requireCashMatch 不重建投影，入账的额度必须
	// 自己按增量应用到 Redis，否则订单已 paid、余额却停在旧值。
	if _, err := s.applyTopupProjection(ctx, o.TenantID, TopupRecharge, o.OrderNo, -o.AmountCent); err != nil {
		return nil, fmt.Errorf("订单已支付入账，余额投影刷新失败：%w", err)
	}
	return o, nil
}

// RefundResult 退款结果（展示退款量与余额，单位分）。
// OrderNo 按订单退时是订单号，按金额退时为空；AmountCent 相应为订单原金额 / 要退的目标金额（分）。
type RefundResult struct {
	OrderNo      string `json:"order_no"`
	AmountCent   int64  `json:"amount_cent"`   // 订单原金额 / 按金额退的目标金额（分）
	RefundCent   int64  `json:"refund_cent"`   // 实际退回 = min(目标, 余额)（分）
	BalanceAfter int64  `json:"balance_after"` // 退款后余额（分）
}

// RefundRecharge 充值退款（话费式）：只退已支付订单，退款量 = min(订单额度, 当前余额)，绝不退负。
func (s *Store) RefundRecharge(ctx context.Context, tenantID uint64, orderNo string) (*RefundResult, error) {
	locked, release, err := s.lockCash(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	return locked.refundRechargeCash(locked.cashSQLContext(), tenantID, orderNo)
}

func (s *Store) refundRechargeCash(ctx context.Context, tenantID uint64, orderNo string) (*RefundResult, error) {
	o, err := s.rechargeByOrderNo(ctx, orderNo)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, fmt.Errorf("充值订单不存在: %s", orderNo)
	}
	if o.TenantID != tenantID {
		return nil, fmt.Errorf("无权操作他人订单: %s", orderNo)
	}
	if o.Status == RechargeRefunded {
		if err := s.requireCashMatch(ctx, tenantID); err != nil {
			return nil, fmt.Errorf("订单已退款，余额投影待恢复：%w", err)
		}
		// 重放同样补应用投影；历史行的实际退额以流水为准（-Amount）。
		var prior Topup
		delta := int64(0)
		if err := s.db.WithContext(ctx).Where("ref_type = ? AND ref_id = ?", TopupRefund, o.OrderNo).First(&prior).Error; err == nil {
			delta = -prior.Amount
		}
		if _, err := s.applyTopupProjection(ctx, tenantID, TopupRefund, o.OrderNo, delta); err != nil {
			return nil, fmt.Errorf("订单已退款，余额投影刷新失败：%w", err)
		}
		return &RefundResult{OrderNo: o.OrderNo, AmountCent: o.AmountCent, RefundCent: 0, BalanceAfter: mustBalance(s, ctx, tenantID)}, nil
	}
	if o.Status != RechargePaid {
		return nil, fmt.Errorf("订单 %s 状态 %s，不可退款（仅已支付可退）", orderNo, o.Status)
	}
	bal, err := LedgerBalance(ctx, s.db, tenantID)
	if err != nil {
		return nil, err
	}
	refund := min64(o.AmountCent, bal)
	if refund <= 0 {
		return nil, fmt.Errorf("当前余额为 0，订单 %s 无可退额度", orderNo)
	}
	if err := s.cashMutationAllowed(); err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inserted, err := insertTopup(tx, &Topup{TenantID: tenantID, Source: TopupRefund, Amount: -refund, RefType: TopupRefund, RefID: o.OrderNo, CreatedAt: time.Now()})
		if err != nil {
			return err
		}
		if !inserted {
			return fmt.Errorf("退款流水幂等键冲突")
		}
		if err := addLedgerBalance(tx, tenantID, -refund); err != nil {
			return err
		}
		res := tx.Model(&RechargeOrder{}).Where("id = ? AND status = ?", o.ID, RechargePaid).
			Update("status", RechargeRefunded)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("订单 %s 状态已变化，未退款", o.OrderNo)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := s.requireCashMatch(ctx, tenantID); err != nil {
		return nil, fmt.Errorf("订单已退款入账，余额投影待恢复，请使用同一订单重试：%w", err)
	}
	// 退款在投影上是正向 delta（settle 语义）；同因见 Credit。
	if _, err := s.applyTopupProjection(ctx, tenantID, TopupRefund, o.OrderNo, refund); err != nil {
		return nil, fmt.Errorf("订单已退款入账，余额投影刷新失败：%w", err)
	}
	return &RefundResult{OrderNo: o.OrderNo, AmountCent: o.AmountCent, RefundCent: refund, BalanceAfter: bal - refund}, nil
}

// RefundAmount 按金额退款（不绑定订单，话费式）：退款量 = min(要退的金额, 当前余额)，绝不退负。
// idemKey 是幂等锚点（topup ref = refund:idemKey）；同 key 重试返回已退结果，不再动余额。
func (s *Store) RefundAmount(ctx context.Context, tenantID uint64, amountMoney int64, idemKey string) (*RefundResult, error) {
	locked, release, err := s.lockCash(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	return locked.refundAmountCash(locked.cashSQLContext(), tenantID, amountMoney, idemKey)
}

func (s *Store) refundAmountCash(ctx context.Context, tenantID uint64, amountMoney int64, idemKey string) (*RefundResult, error) {
	if amountMoney <= 0 {
		return nil, fmt.Errorf("退款金额必须 > 0")
	}
	if amountMoney > quota.MaxCashLua/quota.CentPerYuan {
		return nil, fmt.Errorf("退款金额超出安全范围")
	}
	if idemKey == "" {
		idemKey = newOrderNo() // 直接打 admin 未带锚点时自生成；agent/portal 会显式传
	}
	// 幂等：同锚点已退过 → 直接返回已退结果
	target := amountMoney * quota.CentPerYuan
	var existing Topup
	err := s.db.WithContext(ctx).Where("ref_type = ? AND ref_id = ?", TopupRefund, idemKey).First(&existing).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if err == nil {
		if existing.TenantID != tenantID || existing.Source != TopupRefund || existing.RequestedCent == nil || *existing.RequestedCent != target || existing.Amount >= 0 || existing.Amount < -target {
			return nil, fmt.Errorf("退款幂等键冲突或历史请求不可验证")
		}
		if err := s.requireCashMatch(ctx, tenantID); err != nil {
			return nil, fmt.Errorf("退款已入账，余额投影待恢复：%w", err)
		}
		// 重放同样补应用投影；历史行的实际退额以流水为准。
		if _, err := s.applyTopupProjection(ctx, tenantID, TopupRefund, idemKey, -existing.Amount); err != nil {
			return nil, fmt.Errorf("退款已入账，余额投影刷新失败：%w", err)
		}
		return &RefundResult{OrderNo: "", AmountCent: target, RefundCent: 0, BalanceAfter: mustBalance(s, ctx, tenantID)}, nil
	}
	bal, err := LedgerBalance(ctx, s.db, tenantID)
	if err != nil {
		return nil, err
	}
	refund := min64(target, bal)
	if refund <= 0 {
		return nil, fmt.Errorf("当前余额为 0，无可退额度")
	}
	if err := s.cashMutationAllowed(); err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inserted, err := insertTopup(tx, &Topup{TenantID: tenantID, Source: TopupRefund, Amount: -refund, RequestedCent: &target, RefType: TopupRefund, RefID: idemKey, CreatedAt: time.Now()})
		if err != nil {
			return err
		}
		if !inserted {
			return fmt.Errorf("退款流水幂等键冲突")
		}
		return addLedgerBalance(tx, tenantID, -refund)
	}); err != nil {
		return nil, err
	}
	if err := s.requireCashMatch(ctx, tenantID); err != nil {
		return nil, fmt.Errorf("退款已入账，余额投影待恢复，请使用同一幂等键重试：%w", err)
	}
	// 退款在投影上是正向 delta（settle 语义）；同因见 Credit。
	if _, err := s.applyTopupProjection(ctx, tenantID, TopupRefund, idemKey, refund); err != nil {
		return nil, fmt.Errorf("退款已入账，余额投影刷新失败：%w", err)
	}
	return &RefundResult{OrderNo: "", AmountCent: target, RefundCent: refund, BalanceAfter: bal - refund}, nil
}

// ---------- R2 商城充值闭环：Credit / RefundCent（纯新增，不动 Reserve/Settle/Reverse） ----------

// Credit 入账（R2 充值闭环 gRPC 入口）：复用 topups 同步事务路径——
// topup 行 + tenants.ledger_balance 同事务提交，uk_ref(ref_type, ref_id) 是幂等提交点。
// 同 ref 重放一律 no-op（created=false，余额不变）；ref 属于其他租户 → FailedPrecondition。
// amountCent<=0 / ref 非法 → InvalidArgument。返回入账后余额（账本口径，Redis 投影已对齐）。
func (s *Store) Credit(ctx context.Context, tenantID uint64, amountCent int64, refType, refID string) (int64, bool, error) {
	if tenantID == 0 {
		return 0, false, status.Errorf(codes.InvalidArgument, "tenant_id 必须 > 0")
	}
	if amountCent <= 0 {
		return 0, false, status.Errorf(codes.InvalidArgument, "amount_cent 必须 > 0")
	}
	// ref_type 兼作 topups.source（VARCHAR(16)）；ref_id 为 VARCHAR(64)。
	if refType == "" || len(refType) > 16 {
		return 0, false, status.Errorf(codes.InvalidArgument, "ref_type 长度须为 1-16")
	}
	if refID == "" || len(refID) > 64 {
		return 0, false, status.Errorf(codes.InvalidArgument, "ref_id 长度须为 1-64")
	}
	if err := s.requireActiveTenant(ctx, tenantID); err != nil {
		return 0, false, err
	}
	locked, release, err := s.lockCash(ctx, tenantID)
	if err != nil {
		return 0, false, err
	}
	defer release()
	return locked.creditCash(locked.cashSQLContext(), tenantID, amountCent, refType, refID)
}

func (s *Store) creditCash(ctx context.Context, tenantID uint64, amountCent int64, refType, refID string) (int64, bool, error) {
	// 幂等预读：同 ref 已入账 → no-op 返回当前余额（重放金额差异不动账）。
	var existing Topup
	err := s.db.WithContext(ctx).Where("ref_type = ? AND ref_id = ?", refType, refID).First(&existing).Error
	if err == nil {
		if existing.TenantID != tenantID {
			return 0, false, status.Errorf(codes.FailedPrecondition, "ref 已被其他租户使用: %s/%s", refType, refID)
		}
		if err := s.requireCashMatch(ctx, tenantID); err != nil {
			return 0, false, status.Errorf(codes.Unavailable, "已入账，余额投影待恢复，请用同一 ref 重试：%v", err)
		}
		// 重放也要把增量应用到投影：首次入账可能因 Redis 故障没刷成投影，
		// 错误信息正是让调用方「用同一 ref 重试」。topup 标记保证已应用过的不再动账。
		bal, err := s.applyTopupProjection(ctx, tenantID, refType, refID, -amountCent)
		if err != nil {
			return 0, false, status.Errorf(codes.Unavailable, "已入账，余额投影刷新失败：%v", err)
		}
		return bal, false, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, false, err
	}
	if err := s.requireCashMatch(ctx, tenantID); err != nil {
		return 0, false, err
	}
	bal, err := LedgerBalance(ctx, s.db, tenantID)
	if err != nil {
		return 0, false, err
	}
	if bal < 0 || bal > quota.MaxCashLua-amountCent {
		return 0, false, status.Errorf(codes.FailedPrecondition, "入账后余额超出安全范围")
	}
	if err := s.cashMutationAllowed(); err != nil {
		return 0, false, err
	}
	created := false
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inserted, err := insertTopup(tx, &Topup{TenantID: tenantID, Source: refType, Amount: amountCent, RefType: refType, RefID: refID, CreatedAt: time.Now()})
		if err != nil {
			return err
		}
		if !inserted {
			// 并发重放撞 uk_ref（提交点被预读到事务之间落库的获胜行占用）。
			// 口径必须与预读路径一致：复核获胜行租户，跨租户 fail-closed，
			// 不给错误租户静默 no-op；同租户并发重放才是 no-op。
			var winner Topup
			if err := tx.Where("ref_type = ? AND ref_id = ?", refType, refID).First(&winner).Error; err != nil {
				return err
			}
			if winner.TenantID != tenantID {
				return status.Errorf(codes.FailedPrecondition, "ref 已被其他租户使用: %s/%s", refType, refID)
			}
			return nil
		}
		created = true
		return addLedgerBalance(tx, tenantID, amountCent)
	}); err != nil {
		return 0, false, err
	}
	// 入账只动 MySQL 账本，Redis 投影不会自己跟上：requireCashMatch 在批量
	// 模式下遇到「key 存在但与账本不等」按设计放行（Redis 是权威，不能拿旧列
	// 盖回去），而 GetBalance 只在 key 缺失时重建。结果是账本已加钱、投影仍是
	// 旧值——用户看到 0 元，Reserve 读到 0 直接拒付，钱在账上却花不出去。
	// 所以在锁内把净额按增量应用到投影上（不是用账本列覆盖：批量窗口里账本列
	// 落后于 Redis，覆盖会把在途扣款复活）。
	if err := s.requireCashMatch(ctx, tenantID); err != nil {
		return 0, false, status.Errorf(codes.Unavailable, "已入账，余额投影待恢复，请用同一 ref 重试：%v", err)
	}
	live, err := s.applyTopupProjection(ctx, tenantID, refType, refID, -amountCent)
	if err != nil {
		return 0, false, status.Errorf(codes.Unavailable, "已入账，余额投影刷新失败：%v", err)
	}
	return live, created, nil
}

// applyTopupProjection 把一笔入账/退款的净额恰好应用一次到 Redis 投影。
//
// 为什么是增量而不是重建：批量落账模式下账本列落后于 Redis（pending 里还有未落库
// 的 reserve/settle 净额）。用账本列覆盖投影会把在途扣款「复活」，并发请求能再花
// 一次；而增量保持不变式「Redis = 账本列 + pending」，在有在途流量时同样成立。
//
// 投影 key 缺失时不按 0 起算（会丢 initial_quota），而是补种一次再应用——补种走
// rebuildCash，它自带批量窗口哨兵，窗口内只能放弃（Redis 才是权威值，等下一轮）。
//
// 返回值：应用后 Redis 上的余额。delta 语义同 settle：正数=扣减，负数=退回。
//
// 非批量模式不需要这一步：调用方前面的 requireCashMatch 发现投影与账本不符时
// 会直接 rebuildCash 到账本（账本已含本次增量），再增量应用就重复记账了。
// 批量模式则相反——requireCashMatch 遇到「key 存在但与账本不等」按设计放行，
// 重建根本不会发生，所以必须在这里补增量。
func (s *Store) applyTopupProjection(ctx context.Context, tenantID uint64, refType, refID string, delta int64) (int64, error) {
	if s.batch == nil {
		return s.getBalance(ctx, tenantID)
	}
	guard := TopupGuardKey(refType, refID)
	res, err := s.runCashLua(ctx, topupLua, []string{BalanceKey(tenantID), guard}, delta)
	if err != nil {
		return 0, status.Errorf(codes.Unavailable, "topup lua: %v", err)
	}
	code, bal, _ := parseLuaTriple(res)
	if code != -1 {
		return bal, nil
	}
	// 投影缺失：补种后再应用一次。补种失败（批量窗口内）只能放弃——
	// 此时 Redis 缺键是已知的「待下一轮收敛」状态，不能凭旧列编一个值。
	if _, err := s.rebuildCash(ctx, tenantID, "", ""); err != nil {
		return 0, status.Errorf(codes.Unavailable, "topup projection seed: %v", err)
	}
	res, err = s.runCashLua(ctx, topupLua, []string{BalanceKey(tenantID), guard}, delta)
	if err != nil {
		return 0, status.Errorf(codes.Unavailable, "topup lua: %v", err)
	}
	code, bal, _ = parseLuaTriple(res)
	if code == -1 {
		return 0, status.Errorf(codes.Unavailable, "topup projection missing after seed")
	}
	return bal, nil
}

// RefundCent 按分退款（R2 商城冲退 gRPC 入口）：退款量 = min(amountCent, 当前余额)，绝不退负。
// ref 是幂等锚点（topups ref_type="refund", ref_id=ref，复用 RefundAmount 同一幂等机制）；
// 同 ref 重试返回 refunded=0（no-op）；同 ref 不同金额/租户 → FailedPrecondition（与
// RefundAmount 重放校验同口径）。余额为 0 无可退 → FailedPrecondition。
func (s *Store) RefundCent(ctx context.Context, tenantID uint64, amountCent int64, ref string) (int64, error) {
	if tenantID == 0 {
		return 0, status.Errorf(codes.InvalidArgument, "tenant_id 必须 > 0")
	}
	if amountCent <= 0 {
		return 0, status.Errorf(codes.InvalidArgument, "amount_cent 必须 > 0")
	}
	if ref == "" || len(ref) > 64 {
		return 0, status.Errorf(codes.InvalidArgument, "ref 长度须为 1-64")
	}
	if err := s.requireActiveTenant(ctx, tenantID); err != nil {
		return 0, err
	}
	locked, release, err := s.lockCash(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	defer release()
	return locked.refundCentCash(locked.cashSQLContext(), tenantID, amountCent, ref)
}

func (s *Store) refundCentCash(ctx context.Context, tenantID uint64, amountCent int64, ref string) (int64, error) {
	// 幂等：同锚点已退过 → 直接返回已退结果（refunded=0），不再动余额。
	var existing Topup
	err := s.db.WithContext(ctx).Where("ref_type = ? AND ref_id = ?", TopupRefund, ref).First(&existing).Error
	if err == nil {
		if existing.TenantID != tenantID || existing.Source != TopupRefund || existing.RequestedCent == nil || *existing.RequestedCent != amountCent || existing.Amount >= 0 || existing.Amount < -amountCent {
			return 0, status.Errorf(codes.FailedPrecondition, "退款幂等键冲突或历史请求不可验证")
		}
		if err := s.requireCashMatch(ctx, tenantID); err != nil {
			return 0, status.Errorf(codes.Unavailable, "退款已入账，余额投影待恢复，请用同一 ref 重试：%v", err)
		}
		// 与 Credit 同理：重放要补应用投影（topup 标记保证不会重复动账）。
		// 历史行的实际退额是 -existing.Amount，不是本次请求的 amountCent。
		if _, err := s.applyTopupProjection(ctx, tenantID, TopupRefund, ref, -existing.Amount); err != nil {
			return 0, status.Errorf(codes.Unavailable, "退款已入账，余额投影刷新失败：%v", err)
		}
		return 0, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	if err := s.requireCashMatch(ctx, tenantID); err != nil {
		return 0, err
	}
	bal, err := LedgerBalance(ctx, s.db, tenantID)
	if err != nil {
		return 0, err
	}
	refund := min64(amountCent, bal)
	if refund <= 0 {
		return 0, status.Errorf(codes.FailedPrecondition, "当前余额为 %d，无可退额度", bal)
	}
	if err := s.cashMutationAllowed(); err != nil {
		return 0, err
	}
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inserted, err := insertTopup(tx, &Topup{TenantID: tenantID, Source: TopupRefund, Amount: -refund, RequestedCent: &amountCent, RefType: TopupRefund, RefID: ref, CreatedAt: time.Now()})
		if err != nil {
			return err
		}
		if !inserted {
			return status.Errorf(codes.FailedPrecondition, "退款流水幂等键冲突")
		}
		return addLedgerBalance(tx, tenantID, -refund)
	}); err != nil {
		return 0, err
	}
	if err := s.requireCashMatch(ctx, tenantID); err != nil {
		return 0, status.Errorf(codes.Unavailable, "退款已入账，余额投影待恢复，请用同一 ref 重试：%v", err)
	}
	// 与 Credit 同因：退款只改 MySQL 账本，必须把净额按增量应用到 Redis 投影，
	// 否则余额查询继续返回退款前的旧值（多显示一份已退掉的钱，可被继续消费）。
	// 退款在投影上是正向 delta（settle 语义：新余额 = 旧余额 - delta）。
	if _, err := s.applyTopupProjection(ctx, tenantID, TopupRefund, ref, refund); err != nil {
		return 0, status.Errorf(codes.Unavailable, "退款已入账，余额投影刷新失败：%v", err)
	}
	return refund, nil
}

// requireActiveTenant 入账/退款前置校验：租户必须存在且未停用（防止孤儿流水/停用租户动账）。
func (s *Store) requireActiveTenant(ctx context.Context, tenantID uint64) error {
	var row Tenant
	if err := s.db.WithContext(ctx).First(&row, tenantID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return status.Errorf(codes.NotFound, "tenant not found: %d", tenantID)
		}
		return err
	}
	if row.Status != 0 {
		return status.Errorf(codes.FailedPrecondition, "tenant disabled: %d", tenantID)
	}
	return nil
}

// ---------- 订阅 ----------

// SubscribePlan 订阅套餐（M9 起 GPT Plus 式）：只开通「每窗口 token 额度资格」，不再入账钱。
// 月费是模拟价不接真钱；额度内使用免费（Reserve 走 funding=subscription），余额不动。
func (s *Store) SubscribePlan(ctx context.Context, tenantID uint64, planID uint64) (*Subscription, error) {
	p, err := s.GetPlan(ctx, planID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("套餐不存在: %d", planID)
	}
	if p.Status != 0 {
		return nil, fmt.Errorf("套餐已下架: %s", p.Name)
	}
	if p.PlanType != PlanTypeRecurring {
		return nil, fmt.Errorf("该套餐已不支持订购（仅定期订阅在售）: %s", p.Name)
	}
	sub, err := s.getEntitledRecurring(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if sub != nil {
		return nil, fmt.Errorf("已有本期权益中的定期订阅（套餐#%d），请等待本期到期；续费中的订阅可改套餐", sub.PlanID)
	}
	now := time.Now()
	end := now.Add(time.Duration(p.ValidityDays) * 24 * time.Hour)
	sub = &Subscription{
		TenantID: tenantID, PlanID: p.ID, PlanType: p.PlanType,
		Status: SubActive, AutoRenew: true,
		CycleStart: &now, CycleEnd: &end,
		CycleNum: 1, QuotaGranted: 0, // 额度资格，无钱可授
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.db.WithContext(ctx).Create(sub).Error; err != nil {
		return nil, err
	}
	return sub, nil
}

// CancelResult 退订结果（当期不退，退款金额恒 0）。
type CancelResult struct {
	PlanName        string     `json:"plan_name"`
	Refund          int64      `json:"refund"` // 恒 0（当期不退，只停续费）
	CurrentCycleEnd *time.Time `json:"current_cycle_end"`
}

// CancelSubscription 退订。只针对定期订阅：停续费、本期用到期，当期不退（话费口径）。
// 一次性套餐无续费可退 → 明确拒绝（用户口径：买断不可退订）。
func (s *Store) CancelSubscription(ctx context.Context, tenantID uint64) (*CancelResult, error) {
	sub, err := s.GetActiveRecurring(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if sub == nil {
		// 区分「只有一次性套餐」与「完全没有订阅」，给用户准确拒绝文案
		var oneTime int64
		s.db.WithContext(ctx).Model(&Subscription{}).
			Where("tenant_id = ? AND status = ? AND plan_type = ?", tenantID, SubActive, PlanTypeOneTime).
			Count(&oneTime)
		if oneTime > 0 {
			return nil, fmt.Errorf("当前只有一次性套餐（买断不可退订），无定期订阅可退")
		}
		return nil, fmt.Errorf("无生效中的订阅")
	}
	now := time.Now()
	res := s.db.WithContext(ctx).Model(&Subscription{}).
		Where("id = ? AND status = ?", sub.ID, SubActive).
		Updates(map[string]any{"auto_renew": false, "status": SubCancelled, "cancelled_at": now, "updated_at": now})
	if res.Error != nil {
		return nil, res.Error
	}
	p, _ := s.GetPlan(ctx, sub.PlanID)
	name := ""
	if p != nil {
		name = p.Name
	}
	return &CancelResult{PlanName: name, Refund: 0, CurrentCycleEnd: sub.CycleEnd}, nil
}

// ChangePlan 改套餐：仅定期订阅之间，记录 pending_plan_id 下期生效（运营商口径）。
func (s *Store) ChangePlan(ctx context.Context, tenantID uint64, newPlanID uint64) error {
	sub, err := s.GetActiveRecurring(ctx, tenantID)
	if err != nil {
		return err
	}
	if sub == nil {
		var oneTime int64
		s.db.WithContext(ctx).Model(&Subscription{}).
			Where("tenant_id = ? AND status = ? AND plan_type = ?", tenantID, SubActive, PlanTypeOneTime).
			Count(&oneTime)
		if oneTime > 0 {
			return fmt.Errorf("一次性套餐不支持改套餐（买断不变更）")
		}
		return fmt.Errorf("无生效中的订阅")
	}
	p, err := s.GetPlan(ctx, newPlanID)
	if err != nil {
		return err
	}
	if p == nil || p.Status != 0 || p.PlanType != PlanTypeRecurring {
		return fmt.Errorf("目标套餐无效或非定期订阅: %d", newPlanID)
	}
	res := s.db.WithContext(ctx).Model(&Subscription{}).
		Where("id = ? AND status = ?", sub.ID, SubActive).
		Updates(map[string]any{"pending_plan_id": newPlanID, "updated_at": time.Now()})
	if res.Error != nil {
		return res.Error
	}
	return nil
}

// RenewDueSubscriptions 续费器：扫到期且 auto_renew 的订阅，推进下一计费周期并应用 pending 改套餐。
// M9 起额度窗口是滚动实时推导的（消费随 created_at 滑出窗口自动恢复），续费器不再动钱。
func (s *Store) RenewDueSubscriptions(ctx context.Context) (int, error) {
	now := time.Now()
	var subs []Subscription
	if err := s.db.WithContext(ctx).
		Where("status = ? AND auto_renew = ? AND cycle_end IS NOT NULL AND cycle_end <= ?",
			SubActive, true, now).Find(&subs).Error; err != nil {
		return 0, err
	}
	count := 0
	for _, sub := range subs {
		planID := sub.PlanID
		if sub.PendingPlanID != nil {
			planID = *sub.PendingPlanID
		}
		p, err := s.GetPlan(ctx, planID)
		if err != nil {
			continue
		}
		if p == nil || p.Status != 0 || p.PlanType != PlanTypeRecurring {
			// 目标套餐不可用：停止续费，本期用到自然结束
			_ = s.db.WithContext(ctx).Model(&Subscription{}).
				Where("id = ?", sub.ID).Update("auto_renew", false).Error
			continue
		}
		newStart := *sub.CycleEnd
		newEnd := newStart.Add(time.Duration(p.ValidityDays) * 24 * time.Hour)
		_ = s.db.WithContext(ctx).Model(&Subscription{}).
			Where("id = ? AND status = ?", sub.ID, SubActive).
			Updates(map[string]any{
				"plan_id": planID, "cycle_start": newStart, "cycle_end": newEnd,
				"cycle_num":       sub.CycleNum + 1,
				"pending_plan_id": nil, "updated_at": now,
			}).Error
		count++
	}
	return count, nil
}

// ---------- R2.5 商城月卡闭环：ActivateSubscription / CancelSubscriptionRef（纯新增，不动既有订阅路径） ----------

// TopupSubActivateRefType 订阅开通幂等锚的 ref_type（复用 topups 复合唯一键 uk_topup_ref）。
const TopupSubActivateRefType = "mall-sub"

// ActivateResult 开通/续期结果。
type ActivateResult struct {
	Sub       *Subscription // 生效中的订阅行（重放时为当前订阅；可能为 nil）
	Activated bool          // true=本次调用生效（开通或续一期）；false=同 ref 重放 no-op
	IsRenewal bool          // true=本次为续一期（自本期期满顺延一个周期）
}

// ActivateSubscription 开通/续期月卡（R2.5 gRPC 入口）：
//   - 无本期权益 → 按 plan 开通本期（模拟月费校验：套餐在售且为定期订阅即可，不接真钱、不动余额）；
//   - 已有本期权益（active/cancelled 且未到期）→ 自本期期满顺延一个周期，即 RenewDueSubscriptions
//     的单租户等价（newStart=旧 cycle_end 无缝衔接、cycle_num+1）；显式续购同时复活 auto_renew；
//     跨套餐 fail-closed（换套餐走既有 ChangePlan「下期生效」口径，不在购买路径静默变更）；
//   - 已过期未续（stale active，到期标记无人写）→ 从 now 起新一期（原行续用，不新增 active 行）。
//
// 幂等锚复用 topups uk_ref（零 schema 改动）：订阅行无 ref 列，改为同事务写一条 0 元流水
// （source=subscription, ref_type="mall-sub", ref_id=ref）作为提交点——余额公式 Σtopups 不受
// 0 元行影响，且天然成为程序化开通的审计流水。同 ref 重放 no-op 返回当前订阅（幂等预读先于
// 套餐校验：重放不受套餐下架/改价影响，重放载荷不一致不动订阅，与 Credit「重放不校验金额」
// 同口径）；跨租户 ref → FailedPrecondition（与 Credit 同口径）。
func (s *Store) ActivateSubscription(ctx context.Context, tenantID, planID uint64, ref string) (*ActivateResult, error) {
	if tenantID == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "tenant_id 必须 > 0")
	}
	if planID == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "plan_id 必须 > 0")
	}
	if ref == "" || len(ref) > 64 {
		return nil, status.Errorf(codes.InvalidArgument, "ref 长度须为 1-64")
	}
	if err := s.requireActiveTenant(ctx, tenantID); err != nil {
		return nil, err
	}
	// 与充值/退款/退订/并发开通互斥（每租户现金锁）：续期判定与写入必须串行。
	locked, release, err := s.lockCash(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	return locked.activateSubscriptionCash(locked.cashSQLContext(), tenantID, planID, ref)
}

func (s *Store) activateSubscriptionCash(ctx context.Context, tenantID, planID uint64, ref string) (*ActivateResult, error) {
	// 幂等预读先行（先于套餐校验，与 Credit 的重放次序同口径）：同 ref 已激活过 →
	// no-op 返回当前订阅，不再做套餐在售校验——激活成功后套餐被下架/改价，worker 用
	// 同一 ref 重试必须仍 no-op（重放是 worker 重试不是新意图，载荷不参与判定）。
	var marker Topup
	err := s.db.WithContext(ctx).Where("ref_type = ? AND ref_id = ?", TopupSubActivateRefType, ref).First(&marker).Error
	if err == nil {
		if marker.TenantID != tenantID {
			return nil, status.Errorf(codes.FailedPrecondition, "ref 已被其他租户使用: %s/%s", TopupSubActivateRefType, ref)
		}
		sub, subErr := s.getEntitledRecurring(ctx, tenantID)
		if subErr != nil {
			return nil, subErr
		}
		return &ActivateResult{Sub: sub, Activated: false}, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	// 月费校验（模拟，不接真钱）：套餐在售且为定期订阅（仅新激活/续期路径需要）。
	p, err := s.GetPlan(ctx, planID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, status.Errorf(codes.NotFound, "plan not found: %d", planID)
	}
	if p.Status != 0 {
		return nil, status.Errorf(codes.FailedPrecondition, "套餐已下架: %s", p.Name)
	}
	if p.PlanType != PlanTypeRecurring {
		return nil, status.Errorf(codes.FailedPrecondition, "仅定期订阅可开通: %s", p.Name)
	}

	now := time.Now()
	period := time.Duration(p.ValidityDays) * 24 * time.Hour
	if period <= 0 {
		return nil, status.Errorf(codes.FailedPrecondition, "套餐计费周期非法: %s", p.Name)
	}
	entitled, err := s.getEntitledRecurring(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if entitled != nil {
		// 同套餐才续期；跨套餐 fail-closed。
		nextPlanID := entitled.PlanID
		if entitled.PendingPlanID != nil {
			nextPlanID = *entitled.PendingPlanID
		}
		if nextPlanID != p.ID {
			return nil, status.Errorf(codes.FailedPrecondition,
				"已有其他套餐的未到期订阅（套餐#%d），续购须同套餐；换套餐走 ChangePlan 口径", nextPlanID)
		}
	}
	if err := s.cashMutationAllowed(); err != nil {
		return nil, err
	}
	markerInserted := false
	var result *ActivateResult
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 0 元激活锚：uk_topup_ref 是幂等提交点；0 元不进余额公式（Σtopups 不变）。
		inserted, err := insertTopup(tx, &Topup{TenantID: tenantID, Source: TopupSubscription, Amount: 0, RefType: TopupSubActivateRefType, RefID: ref, CreatedAt: now})
		if err != nil {
			return err
		}
		if !inserted {
			// 并发重放撞 uk_ref（提交点被预读到事务之间落库的获胜行占用；batch 模式
			// 锁是进程内互斥，跨进程同租户并发时此分支是活的正确性保障）。
			// 口径与预读一致：复核获胜行租户，跨租户 fail-closed，不给错误租户静默 no-op；
			// 同租户并发按重放处理（获胜方已变更订阅，本方跳过写入）。
			// 获胜行复核用锁读（FOR UPDATE，当前读）：RR 快照早于获胜事务提交时
			// 普通读不可见会误报 not found，锁读永远读到最新已提交行。
			var winner Topup
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("ref_type = ? AND ref_id = ?", TopupSubActivateRefType, ref).First(&winner).Error; err != nil {
				return err
			}
			if winner.TenantID != tenantID {
				return status.Errorf(codes.FailedPrecondition, "ref 已被其他租户使用: %s/%s", TopupSubActivateRefType, ref)
			}
			return nil
		}
		markerInserted = true
		switch {
		case entitled == nil:
			// 首次开通（含历史 cancelled 已过期的租户：无本期权益 → 新行）。
			start := now
			end := now.Add(period)
			row := &Subscription{
				TenantID: tenantID, PlanID: p.ID, PlanType: p.PlanType,
				Status: SubActive, AutoRenew: true,
				CycleStart: &start, CycleEnd: &end,
				CycleNum: 1, QuotaGranted: 0, // 额度资格，无钱可授
				CreatedAt: now, UpdatedAt: now,
			}
			if err := tx.Create(row).Error; err != nil {
				return err
			}
			result = &ActivateResult{Sub: row, Activated: true}
		case entitled.CycleEnd != nil && entitled.CycleEnd.After(now):
			// 未到期续一期（active 或退订未到期的当期权益）：RenewDue 单租户等价——
			// newStart=旧 end（当期权益无缝）、cycle_num+1、应用 pending 换套餐
			// （同套餐校验已保证 p.ID == nextPlanID，写 plan_id 即「应用 pending」，
			// 与 RenewDue 应用 pending 后清字段同终态）；显式续购复活 auto_renew、
			// 清 cancelled/pending。
			newStart := *entitled.CycleEnd
			newEnd := newStart.Add(period)
			if err := tx.Model(&Subscription{}).Where("id = ?", entitled.ID).Updates(map[string]any{
				"plan_id": p.ID, "cycle_start": newStart, "cycle_end": newEnd,
				"cycle_num": entitled.CycleNum + 1,
				"status":    SubActive, "auto_renew": true,
				"pending_plan_id": nil, "cancelled_at": nil, "updated_at": now,
			}).Error; err != nil {
				return err
			}
			row := *entitled
			row.PlanID = p.ID
			row.CycleStart, row.CycleEnd, row.CycleNum = &newStart, &newEnd, entitled.CycleNum+1
			row.Status, row.AutoRenew, row.PendingPlanID, row.CancelledAt = SubActive, true, nil, nil
			result = &ActivateResult{Sub: &row, Activated: true, IsRenewal: true}
		default:
			// 已过期未续（stale active）：从 now 起新一期，原行续用（同租户至多一条 active）。
			start := now
			end := now.Add(period)
			if err := tx.Model(&Subscription{}).Where("id = ?", entitled.ID).Updates(map[string]any{
				"plan_id": p.ID, "cycle_start": start, "cycle_end": end,
				"cycle_num": entitled.CycleNum + 1,
				"status":    SubActive, "auto_renew": true,
				"pending_plan_id": nil, "cancelled_at": nil, "updated_at": now,
			}).Error; err != nil {
				return err
			}
			row := *entitled
			row.PlanID = p.ID
			row.CycleStart, row.CycleEnd, row.CycleNum = &start, &end, entitled.CycleNum+1
			row.Status, row.AutoRenew, row.PendingPlanID, row.CancelledAt = SubActive, true, nil, nil
			result = &ActivateResult{Sub: &row, Activated: true, IsRenewal: true}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if !markerInserted {
		// 同租户并发重放：获胜方已生效，本方按 no-op 返回当前订阅。
		sub, subErr := s.getEntitledRecurring(ctx, tenantID)
		if subErr != nil {
			return nil, subErr
		}
		return &ActivateResult{Sub: sub, Activated: false}, nil
	}
	return result, nil
}

// CancelSubscriptionRef 退订（R2.5 gRPC 入口，与 portal/agent 既有 CancelSubscription 并存，
// 不改其行为）：置 auto_renew=0、当期权益保留至期满、不退费（D15）。幂等来自状态定点收敛：
// 已退订（含当期权益中的 cancelled）→ 返回当前订阅与 cancelled=false；无任何生效/当期订阅 →
// NotFound。ref 校验 1-64 并由调用方记入审计日志——不落账本行（退订不动钱，0 元流水反而是
// 账本噪音；激活锚的 0 元行有 uk_ref 提交点职责，退订没有）。
func (s *Store) CancelSubscriptionRef(ctx context.Context, tenantID uint64, ref string) (*Subscription, bool, error) {
	if tenantID == 0 {
		return nil, false, status.Errorf(codes.InvalidArgument, "tenant_id 必须 > 0")
	}
	if ref == "" || len(ref) > 64 {
		return nil, false, status.Errorf(codes.InvalidArgument, "ref 长度须为 1-64")
	}
	if err := s.requireActiveTenant(ctx, tenantID); err != nil {
		return nil, false, err
	}
	locked, release, err := s.lockCash(ctx, tenantID)
	if err != nil {
		return nil, false, err
	}
	defer release()
	ctx = locked.cashSQLContext()

	sub, err := locked.GetActiveRecurring(ctx, tenantID)
	if err != nil {
		return nil, false, err
	}
	if sub != nil {
		now := time.Now()
		res := locked.db.WithContext(ctx).Model(&Subscription{}).
			Where("id = ? AND status = ?", sub.ID, SubActive).
			Updates(map[string]any{"auto_renew": false, "status": SubCancelled, "cancelled_at": now, "updated_at": now})
		if res.Error != nil {
			return nil, false, res.Error
		}
		if res.RowsAffected != 1 {
			return nil, false, status.Errorf(codes.Aborted, "订阅状态已变化，请重试")
		}
		sub.Status, sub.AutoRenew, sub.CancelledAt = SubCancelled, false, &now
		return sub, true, nil
	}
	entitled, err := locked.getEntitledRecurring(ctx, tenantID)
	if err != nil {
		return nil, false, err
	}
	if entitled != nil {
		// 已退订的当期权益订阅：重放 no-op。
		return entitled, false, nil
	}
	return nil, false, status.Errorf(codes.NotFound, "无生效中的订阅")
}

// ---------- AI 会话 / 审计 ----------

// RecordSession 记录/刷新客服会话。
//
// 唯一键原子占用会话，再核对所属租户；冲突不覆盖已有归属。
// 同一租户换登录会话后仍可继续，其他租户即便持有 session_id 也拒绝。
func (s *Store) RecordSession(ctx context.Context, sessionID string, tenantID, apiKeyID uint64, actor ...string) error {
	now := time.Now()
	db := s.db.WithContext(ctx)
	actorSubjectID := ""
	if len(actor) > 0 {
		actorSubjectID = actor[0]
	}
	ses := &AgentSession{SessionID: sessionID, TenantID: tenantID, APIKeyID: apiKeyID, ActorSubjectID: actorSubjectID, CreatedAt: now, LastActiveAt: now}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(ses).Error; err != nil {
		return err
	}
	var owner AgentSession
	if err := db.Where("session_id = ?", sessionID).First(&owner).Error; err != nil {
		return err
	}
	if owner.TenantID != tenantID {
		return ErrSessionTenantMismatch
	}
	// A plain Keycloak subject has no workspace (tenant_id=0); bind the session
	// to that verified subject so another buyer cannot resume it. Workspace
	// sessions record each member's subject as well and stay member-private.
	if actorSubjectID != "" && owner.ActorSubjectID != "" && owner.ActorSubjectID != actorSubjectID {
		return ErrSessionTenantMismatch
	}
	return db.Model(&AgentSession{}).Where("session_id = ? AND tenant_id = ?", sessionID, tenantID).Update("last_active_at", now).Error
}

// RecordAudit 记录一次 AI 工具执行（读/写都记，写操作含确认标记与预览文案）。
// guard 为 P3 Jev 安全决策 JSON（可空）。
func (s *Store) RecordAudit(ctx context.Context, sessionID string, tenantID uint64, tool, args string, confirmed bool, preview, result, outcome, guard string, actor ...string) error {
	actorSubjectID := ""
	if len(actor) > 0 {
		actorSubjectID = actor[0]
	}
	return s.db.WithContext(ctx).Create(&AgentAuditLog{
		SessionID: sessionID, TenantID: tenantID, ActorSubjectID: actorSubjectID, Tool: tool,
		Args: args, Confirmed: confirmed, Preview: preview, Result: result, Outcome: outcome, Guard: guard, CreatedAt: time.Now(),
	}).Error
}

// ListAuditLogs 审计列表（倒序）。tenantID=0 返回全部租户（admin 卖方视角）。
func (s *Store) ListAuditLogs(ctx context.Context, tenantID uint64, limit int) ([]AgentAuditLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := s.db.WithContext(ctx)
	if tenantID > 0 {
		q = q.Where("tenant_id = ?", tenantID)
	}
	var rows []AgentAuditLog
	err := q.Order("id DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// ---------- 内部 helpers ----------

func (s *Store) rechargeByOrderNo(ctx context.Context, orderNo string) (*RechargeOrder, error) {
	var o RechargeOrder
	err := s.db.WithContext(ctx).Where("order_no = ?", orderNo).First(&o).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// requireCashMatch 在租户锁内核对投影。热值与 Redis 一致时不再扫描账本；
// 不一致时仍按流水重建。失败保留已提交的权威流水，重试负责恢复投影。
func (s *Store) requireCashMatch(ctx context.Context, tenantID uint64) error {
	// Unflushed debits live in Redis. Rebuilding from the older column would
	// put that money back and let a concurrent request spend it twice.
	if s.batch != nil && s.batch.behind(tenantID) {
		return nil
	}
	var column int64
	if err := s.db.WithContext(ctx).Model(&Tenant{}).Where("id = ?", tenantID).
		Select("ledger_balance").Scan(&column).Error; err != nil {
		return err
	}
	raw, err := s.rdb.Get(ctx, BalanceKey(tenantID)).Result()
	var observed int64
	var keyPresent bool
	if err == nil {
		observed, err = strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return err
		}
		keyPresent = true
		if observed == column {
			return nil
		}
	} else if !errors.Is(err, goredis.Nil) {
		return err
	}
	ledger, err := LedgerBalance(ctx, s.db, tenantID)
	if err != nil {
		return err
	}
	// 批量入账时 Redis 才是这份余额。比账单高，是 AOF 少了约一秒，不再补扣。
	// 比账单低，是还有扣款没写入 MySQL，不能把较高的旧余额盖回 Redis。
	if keyPresent && s.batch != nil && observed != ledger {
		return nil
	}
	live, err := s.getBalance(ctx, tenantID)
	if err != nil {
		return err
	}
	if live != ledger {
		if _, err = s.rebuildCash(ctx, tenantID, "", ""); err != nil {
			if errors.Is(err, ErrLedgerBehind) {
				// 比对后 flush 恰好开始：本轮信任 Redis，下轮收敛。
				return nil
			}
			return err
		}
		live, err = s.getBalance(ctx, tenantID)
		if err != nil {
			return err
		}
		if live != ledger {
			return fmt.Errorf("账单不一致：可用 %d，账本 %d", live, ledger)
		}
	}
	if column != ledger {
		if err := s.db.WithContext(ctx).Model(&Tenant{}).Where("id = ?", tenantID).
			Update("ledger_balance", ledger).Error; err != nil {
			return err
		}
	}
	return nil
}

func insertTopup(tx *gorm.DB, row *Topup) (bool, error) {
	if err := tx.Create(row).Error; err != nil {
		if isDupKey(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func newOrderNo() string {
	// 与 xid 同理：crypto/rand 16 字节 hex，128bit 全局唯一。
	return "ord_" + randHex(16)
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func mustBalance(s *Store, ctx context.Context, tenantID uint64) int64 {
	b, _ := s.getBalance(ctx, tenantID)
	return b
}

// randHex crypto/rand 生成 n 字节 hex（订单号用，不强依赖时间）。
func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	const hexc = "0123456789abcdef"
	out := make([]byte, n*2)
	for i, v := range b {
		out[i*2] = hexc[v>>4]
		out[i*2+1] = hexc[v&0xf]
	}
	return string(out)
}
