// Package store billing 数据层：MySQL bills 账本 + Redis balance（当前余额）。
//
// Redis 键还在时沿用 Redis。键不在时用 MySQL 账单合计回填。
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	goredis "github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/metrics"
	billingv1 "github.com/frostloom/my-market/pkg/proto/billing/v1"
	"github.com/frostloom/my-market/pkg/quota"

	_ "embed"
)

//go:embed lua/reserve.lua
var reserveLua string

//go:embed lua/compensate.lua
var compensateLua string

//go:embed lua/settle.lua
var settleLua string

//go:embed lua/topup.lua
var topupLua string

// 账单状态机。
const (
	PhaseReserve = "reserve"
	PhaseSettle  = "settle"

	StatusPending  = "pending"
	StatusSettled  = "settled"
	StatusReversed = "reversed"
)

// 计费事件阶段（M10 outbox/audit 的 phase 枚举；usage 是网关流终态上报的持久 marker 阶段）。
const (
	PhaseUsage   = "usage"
	PhaseReverse = "reverse"
)

// 扣费来源（M9）：balance 余额按量扣费 | subscription 订阅额度（token 计额度、不碰钱）。
const (
	FundingBalance      = "balance"
	FundingSubscription = "subscription"
)

// ---------- 表模型（gorm AutoMigrate 与 scripts/schema.sql 保持一致） ----------

// Tenant is the physical AI workspace row. The column name stays tenant_id for
// migration compatibility; new code addresses it as workspace_id.
type Tenant struct {
	ID                 uint64 `gorm:"primaryKey"`
	Name               string `gorm:"size:64;uniqueIndex:uk_name;not null"`
	Kind               string `gorm:"size:16;not null;default:PERSONAL"` // PERSONAL|ORGANIZATION
	CreatedBySubjectID string `gorm:"size:64;not null;default:'';index"`
	InitialQuota       int64  `gorm:"not null;default:0"` // 初始额度，对账重建 balance 的依据
	LedgerBalance      int64  `gorm:"not null;default:0"` // 与账本公式同步的热值；不一致时才重算四次求和
	Status             int8   `gorm:"not null;default:0"` // 0=active 1=disabled
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

type APIKey struct {
	ID                 uint64 `gorm:"primaryKey"`
	TenantID           uint64 `gorm:"not null;index:idx_tenant_status"`
	KeyHash            string `gorm:"size:64;uniqueIndex:uk_key_hash;not null"`
	KeyPrefix          string `gorm:"size:16;not null"`
	Name               string `gorm:"size:64"`
	Status             int8   `gorm:"not null;default:0"`
	CreatedBySubjectID string `gorm:"size:64;not null;default:''"`
	ExpiresAt          *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// WorkspaceMember is the Billing authority for a subject's role in an AI
// workspace. WorkspaceID references tenants.id (the existing billing tenant).
type WorkspaceMember struct {
	ID                 uint64 `gorm:"primaryKey" json:"id"`
	WorkspaceID        uint64 `gorm:"not null;uniqueIndex:uk_workspace_member,priority:1" json:"workspace_id"`
	SubjectID          string `gorm:"size:64;not null;uniqueIndex:uk_workspace_member,priority:2;index" json:"subject_id"`
	Role               string `gorm:"size:16;not null" json:"role"`     // OWNER|DEVELOPER|BILLING_VIEWER
	Status             int8   `gorm:"not null;default:0" json:"status"` // 0=active 1=disabled
	InvitedBySubjectID string `gorm:"size:64;not null;default:''" json:"invited_by_subject_id"`
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func (WorkspaceMember) TableName() string { return "workspace_members" }

type Provider struct {
	MessagesBaseURL  string     `gorm:"size:512;not null;default:''" json:"messages_base_url"`
	ResponsesBaseURL string     `gorm:"size:512;not null;default:''" json:"responses_base_url"`
	ID               uint64     `gorm:"primaryKey" json:"id"`
	Name             string     `gorm:"size:64;uniqueIndex:uk_name;not null" json:"name"`
	BaseURL          string     `gorm:"size:255;not null" json:"base_url"`
	UpstreamKey      string     `gorm:"size:255" json:"upstream_key"`            // 上游 API key（demo 明文存；生产应加密/KMS 引用，转发时才解密）
	CostInCent       int64      `gorm:"not null;default:0" json:"cost_in_cent"`  // 上游成本：输入 分/百万 token（毛利 = 售价 − 成本）
	CostOutCent      int64      `gorm:"not null;default:0" json:"cost_out_cent"` // 上游成本：输出 分/百万 token
	Models           string     `gorm:"type:json" json:"models"`                 // JSON 数组
	Weight           int        `gorm:"not null;default:1" json:"weight"`
	Status           int8       `gorm:"not null;default:0" json:"status"` // 0=active 1=disabled 2=banned
	FailCount        int        `gorm:"not null;default:0" json:"fail_count"`
	ConsecutiveFail  int        `gorm:"not null;default:0" json:"consecutive_fail"`
	CooldownUntil    *time.Time `json:"cooldown_until,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

type Bill struct {
	ID                 uint64  `gorm:"primaryKey"`
	ReserveFingerprint *string `gorm:"size:64"` // nil for historical bills; cannot safely verify replay
	RequestID          string  `gorm:"size:64;not null;uniqueIndex:uk_request_phase,priority:1"`
	Phase              string  `gorm:"size:16;not null;uniqueIndex:uk_request_phase,priority:2"`
	Status             string  `gorm:"size:16;not null;index:idx_recon,priority:1"`
	TenantID           uint64  `gorm:"not null;index:idx_tenant_status_created,priority:1"`
	APIKeyID           uint64  `gorm:"not null"`
	ActorSubjectID     string  `gorm:"size:64;not null;default:'';index:idx_actor_created,priority:1"` // verified subject that caused this usage
	Source             string  `gorm:"size:16;not null;default:''"`                                    // browser|api_key|agent|system
	ProviderID         *uint64 `gorm:"index:idx_provider_created,priority:1"`
	Model              string  `gorm:"size:64"`                          // 调用名 == 目录 model_id
	Funding            string  `gorm:"size:16;not null;default:balance"` // 扣费来源：balance|subscription（M9）
	PreQuota           int64   `gorm:"not null"`                         // 预扣金额（分）
	ReservedCostCent   *int64  `json:"ReservedCostCent,omitempty"`
	ReservedTokens     *int64  // 订阅预占 token；历史未记录的 pending 为 nil
	ReservedTier       *string `gorm:"size:64"` // 预占时档次快照
	ActualQuota        *int64  // settle 实际金额（分）
	DeltaQuota         *int64  // actual - pre（settle 行）
	PromptTokens       *int64
	CompletionTokens   *int64
	// 价格快照（分/百万 token）：reserve 时写入当时目录价，settle 用快照算实际，
	// 使 delta 自洽、历史账单不受 admin 改价影响。
	InPriceCent     *int64
	OutPriceCent    *int64
	UsageReportedAt *time.Time `gorm:"index:idx_recon,priority:2"` // 网关流终态上报的持久 marker
	ErrorCode       string     `gorm:"size:64"`
	CreatedAt       time.Time  `gorm:"index:idx_recon,priority:3;index:idx_tenant_status_created,priority:2;index:idx_provider_created,priority:2;index:idx_actor_created,priority:2"`
}

// ---------- Redis key 前缀规范 ----------

func BalanceKey(tenantID uint64) string     { return fmt.Sprintf("billing:balance:%d", tenantID) }
func ReqGuardKey(requestID string) string   { return fmt.Sprintf("billing:req:%s", requestID) }
func DeltaGuardKey(requestID string) string { return fmt.Sprintf("billing:delta:%s", requestID) }

// TopupGuardKey 入账/退款在 Redis 投影上的应用标记。按 (ref_type, ref_id) 去重，
// 与 topups 表的 uk_ref 同一幂等键：同 ref 重放不会把增量应用第二次。
func TopupGuardKey(refType, refID string) string {
	return fmt.Sprintf("billing:topup:%s:%s", refType, refID)
}

// ---------- Store ----------

type Store struct {
	db             *gorm.DB
	rdb            *goredis.Client
	cash           *cashSession
	authCacheTTL   time.Duration
	authCacheState *authCacheState
	batch          *ledgerBatch
}

func NewStore(db *gorm.DB, rdb *goredis.Client) *Store {
	return &Store{db: db, rdb: rdb}
}

// AutoMigrate 建表/补列（开发便利；生产以 scripts/schema.sql 为准）。
func (s *Store) AutoMigrate() error {
	return s.db.AutoMigrate(&Tenant{}, &APIKey{}, &WorkspaceMember{}, &Provider{}, &Model{}, &Bill{},
		&Plan{}, &Subscription{}, &RechargeOrder{}, &Topup{}, &BalanceVoucher{}, &AgentSession{}, &AgentAuditLog{}, &AgentMessage{},
		&OutboxEvent{}, &AuditEvent{}, &AdminUser{}, &AdminSession{}, &PortalUser{}, &PortalSession{}, &CustomerServiceSettings{},
		&AgentTask{}, &AgentActionEvent{}, &KnowledgeDocument{})
}

// AutoMigrateAgentTasks creates or updates the A2A task and audit event tables.
func (s *Store) AutoMigrateAgentTasks() error {
	return s.db.AutoMigrate(&AgentTask{}, &AgentActionEvent{})
}

// AutoMigrateKnowledgeDocuments creates or updates the runtime knowledge table.
func (s *Store) AutoMigrateKnowledgeDocuments() error {
	return s.db.AutoMigrate(&KnowledgeDocument{})
}

// ---------- 预占（核心） ----------

// Reserve 预占额度。幂等：同一 request_id 只扣一次、只落一行。
//
// 先按 tenant、再按 request 使用同一 MySQL 会话串行化 Lua、SQL 与重建。
// request guard 只能证明请求曾扣款，不能证明失败的调用拥有该次扣款。
// 顺序设计：
//  1. DB 快速查重：已存在该 request_id 的 reserve 行 → 幂等重放，直接返回；
//  2. Redis Lua 原子扣减：guard 幂等——若本 request 已扣过则返回 ALREADY 不重复扣；
//  3. 落 reserve 行：唯一索引 uk_request_phase 兜底并发；插入失败且非重复 → 返回错误，
//     失败后重锁查账本；无行时原子重建余额并清理属于该调用的 guard。
//
// 恢复不用 INCRBY：释放会话期间其他重建可能已归还这笔预扣，不能再加一次。
// Redis 写入同时核验租户 owner，失联的旧会话不能覆盖新持有者的余额。
// ReserveWithReplaySignal preserves Reserve's ledger semantics while allowing
// callers to distinguish a fresh reservation from an existing pending one.
func (s *Store) ReserveWithReplaySignal(ctx context.Context, req *billingv1.ReserveRequest) (*billingv1.ReserveResponse, error) {
	return s.Reserve(context.WithValue(ctx, reserveReplaySignalKey{}, true), req)
}

type reserveReplaySignalKey struct{}

func reserveReplayCode(ctx context.Context) billingv1.ReserveCode {
	if enabled, _ := ctx.Value(reserveReplaySignalKey{}).(bool); enabled {
		return billingv1.ReserveCode_RESERVE_DUPLICATE
	}
	return billingv1.ReserveCode_RESERVE_OK
}

// reserveAttribution copies verified actor/source metadata onto a reservation.
// These fields never participate in the reserve fingerprint: they attribute an
// existing billing request and must not let a replay change which ledger inputs
// the original request used.
func reserveAttribution(row *Bill, req *billingv1.ReserveRequest) {
	if req == nil {
		return
	}
	row.ActorSubjectID = req.GetActorSubjectId()
	row.Source = req.GetSource()
}

type reservePrep struct {
	model        *Model
	modelErr     error
	isSub        bool
	refreshHours int
	tier         string
	quota        int64
	subErr       error
}

type reservePrepKey struct{}

func (s *Store) Reserve(ctx context.Context, req *billingv1.ReserveRequest) (*billingv1.ReserveResponse, error) {
	// Catalog and subscription reads do not need the tenant cash lock. A replay
	// still resolves inside the lock before these results are used.
	prep := reservePrep{}
	prep.model, prep.modelErr = s.GetModelByModelID(ctx, req.Model)
	if prep.modelErr == nil && prep.model != nil && prep.model.Status == 0 {
		prep.isSub, prep.refreshHours, prep.tier, prep.quota, prep.subErr = s.subscriptionAllowancePath(ctx, prep.model, uint64(req.TenantId))
	}
	ctx = context.WithValue(ctx, reservePrepKey{}, prep)
	locked, release, err := s.lockCash(ctx, uint64(req.TenantId))
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "cash lock: %v", err)
	}
	defer release()
	return locked.reserveLocked(ctx, req)
}

func (s *Store) reserveBatched(ctx context.Context, req *billingv1.ReserveRequest, tenantID uint64, pre, inC, outC int64, fingerprint string) (*billingv1.ReserveResponse, error) {
	// The reserve Lua already treats an existing guard as an idempotent replay.
	// A separate GET here is a round trip on every call. Rebuilding Redis from
	// the lagging MySQL column would also put a batched debit back.
	matchStart := time.Now()
	if err := s.requireCashMatch(ctx, tenantID); err != nil {
		return nil, status.Errorf(codes.Unavailable, "reserve cash projection: %v", err)
	}
	metrics.RequestHop("reserve_match", time.Since(matchStart))
	if pre == 0 && (inC > 0 || outC > 0) {
		pre = 1
	}
	owner := rand.Text()
	luaStart := time.Now()
	res, err := s.runCashLua(ctx, reserveLua, []string{BalanceKey(tenantID), ReqGuardKey(req.RequestId)}, pre, owner)
	metrics.RequestHop("reserve_lua", time.Since(luaStart))
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "reserve lua: %v", err)
	}
	code, bal := parseReserveResult(res)
	if code == -1 {
		return &billingv1.ReserveResponse{Code: billingv1.ReserveCode_RESERVE_INSUFFICIENT, BalanceAfter: bal}, nil
	}
	row := &Bill{
		RequestID:          req.RequestId,
		ReserveFingerprint: &fingerprint,
		Phase:              PhaseReserve,
		Status:             StatusPending,
		TenantID:           tenantID,
		APIKeyID:           uint64(req.ApiKeyId),
		Model:              req.Model,
		Funding:            FundingBalance,
		PreQuota:           pre,
		InPriceCent:        &inC,
		OutPriceCent:       &outC,
		CreatedAt:          time.Now(),
	}
	reserveAttribution(row, req)
	if req.ProviderId > 0 {
		pid := uint64(req.ProviderId)
		row.ProviderID = &pid
	}
	if code == 2 {
		return s.replayBatchedReserve(ctx, req, bal)
	}
	enqueueStart := time.Now()
	if err := s.batch.enqueueReserve(s.db, row, pre); err != nil {
		return nil, status.Errorf(codes.Unavailable, "reserve batch: %v", err)
	}
	metrics.RequestHop("reserve_enqueue", time.Since(enqueueStart))
	return &billingv1.ReserveResponse{Code: billingv1.ReserveCode_RESERVE_OK, BillId: int64(row.ID), BalanceAfter: bal}, nil
}

// lockReserveRequest pins the connection for the entire reserve operation.
// SQL inside that operation uses a detached context: driver cancellation would
// close this connection and release the lock before Redis compensation.
// Caller cancellation is still checked before Lua and before the insert.
// The lock name is fixed-length and shared by all billing processes.
func (s *Store) lockReserveRequest(ctx context.Context, requestID string) (*sql.Conn, func(), error) {
	name := fmt.Sprintf("billing:reserve:%x", sha256.Sum256([]byte(requestID)))[:64]
	return s.lockNamed(ctx, name)
}

func (s *Store) lockNamed(ctx context.Context, name string) (*sql.Conn, func(), error) {
	var conn *sql.Conn
	owned := s.cash == nil || s.cash.conn == nil
	if !owned {
		conn = s.cash.conn
	} else {
		db, err := s.db.DB()
		if err != nil {
			return nil, nil, err
		}
		conn, err = db.Conn(ctx)
		if err != nil {
			return nil, nil, err
		}
	}
	var acquired sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, 5)", name).Scan(&acquired); err != nil {
		// A canceled query may have acquired the server lock before its result
		// was lost. Never return that connection to the pool.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		return nil, nil, err
	}
	if !acquired.Valid || acquired.Int64 != 1 {
		if owned {
			_ = conn.Close()
		}
		return nil, nil, errors.New("request lock timed out")
	}
	var releaseOnce sync.Once
	return conn, func() {
		releaseOnce.Do(func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			var released sql.NullInt64
			if err := conn.QueryRowContext(cleanup, "SELECT RELEASE_LOCK(?)", name).Scan(&released); err != nil || !released.Valid || released.Int64 != 1 {
				// A connection with an unreleased session lock cannot be pooled.
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
			if owned {
				_ = conn.Close()
			}
		})
	}, nil
}

// reserveFingerprint binds all billing inputs, including raw estimates. The
// version prefix makes future changes to this encoding explicit.
func reserveFingerprint(req *billingv1.ReserveRequest) string {
	data, _ := json.Marshal([]any{"reserve-v1", req.TenantId, req.ApiKeyId, req.ProviderId, req.Model, req.EstPromptTokens, req.MaxCompletionTokens})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func reserveFingerprintForContext(ctx context.Context, req *billingv1.ReserveRequest) string {
	if digest := controlplane.ReserveContent(ctx); digest != "" {
		data, _ := json.Marshal([]any{"reserve-v2", req.TenantId, req.ApiKeyId, req.ProviderId, req.Model, req.EstPromptTokens, req.MaxCompletionTokens, digest})
		return fmt.Sprintf("%x", sha256.Sum256(data))
	}
	return reserveFingerprint(req)
}

func verifyReserveReplay(row *Bill, req *billingv1.ReserveRequest) error {
	return verifyReserveReplayWithContext(context.Background(), row, req)
}

func verifyReserveReplayWithContext(ctx context.Context, row *Bill, req *billingv1.ReserveRequest) error {
	if row.ReserveFingerprint == nil || *row.ReserveFingerprint != reserveFingerprintForContext(ctx, req) {
		return status.Error(codes.FailedPrecondition, "request id already used with different or unverifiable reserve parameters")
	}
	// A completed or reversed reservation no longer authorizes another upstream
	// request. A pending row with usage already reported has also passed the
	// upstream boundary and must not be treated as a fresh reservation.
	if row.Status != StatusPending || row.UsageReportedAt != nil {
		return status.Error(codes.FailedPrecondition, "reservation is finalized or usage already reported")
	}
	return nil
}

func (s *Store) reserveLocked(ctx context.Context, req *billingv1.ReserveRequest) (*billingv1.ReserveResponse, error) {
	dbctx := ctx
	// Enforce tenant status before either fresh reservations or legacy replay;
	// subscription-funded requests do not pass through cash balance rebuild.
	// The batch path remembers an active tenant so later calls stay on Redis.
	tenantID := uint64(req.TenantId)
	if s.batch == nil || !s.batch.tenantActive(tenantID) {
		var tenant Tenant
		if err := s.db.WithContext(dbctx).Select("id", "status").First(&tenant, tenantID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, status.Error(codes.PermissionDenied, "tenant unavailable")
			}
			return nil, status.Errorf(codes.Unavailable, "tenant lookup: %v", err)
		}
		if tenant.Status != 0 {
			return nil, status.Error(codes.PermissionDenied, "tenant unavailable")
		}
		if s.batch != nil {
			s.batch.rememberTenant(tenantID)
		}
	}
	fingerprint := reserveFingerprintForContext(ctx, req)
	var row *Bill
	if s.batch != nil {
		row = s.batch.copyReserve(req.RequestId)
	} else if found, err := s.getReserve(ctx, req.RequestId); err != nil {
		return nil, status.Errorf(codes.Unavailable, "reserve lookup: %v", err)
	} else {
		row = found
	}
	if row != nil {
		if err := verifyReserveReplayWithContext(ctx, row, req); err != nil {
			return nil, err
		}
		bal, err := s.balanceOrEnsure(ctx, uint64(req.TenantId))
		if err != nil {
			return nil, err
		}
		return &billingv1.ReserveResponse{Code: reserveReplayCode(ctx), BillId: int64(row.ID), BalanceAfter: bal}, nil
	}
	// 目录是计费权威：未上架/不存在的模型直接拒绝（gateway 映射为 400「模型未上架/已下架」）。
	prep, prepared := ctx.Value(reservePrepKey{}).(reservePrep)
	var model *Model
	var err error
	if prepared {
		model, err = prep.model, prep.modelErr
	} else {
		model, err = s.GetModelByModelID(dbctx, req.Model)
	}
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "model lookup: %v", err)
	}
	if model == nil || model.Status != 0 {
		return nil, status.Errorf(codes.InvalidArgument, "model unavailable or not listed: %s", req.Model)
	}
	// 预扣 = 估算用量按目录价 ×1.2 安全系数；价格快照落 bill，settle 用快照多退少补。
	estCompletion := req.MaxCompletionTokens
	pre, err := quota.ReserveCostCentChecked(req.EstPromptTokens, estCompletion, model.InputPriceCent, model.OutputPriceCent)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid reserve cost: %v", err)
	}
	inC, outC := model.InputPriceCent, model.OutputPriceCent

	// M9 订阅额度路径判定：有活跃订阅 + 该模型档次在套餐额度内 → 走订阅额度（token 计额度、不碰钱）。
	// 免费档/无标签模型、无订阅 → 余额路径（原逻辑不变）。
	var isSub bool
	var refreshHours int
	var tier string
	var quota int64
	if prepared {
		isSub, refreshHours, tier, quota, err = prep.isSub, prep.refreshHours, prep.tier, prep.quota, prep.subErr
	} else {
		isSub, refreshHours, tier, quota, err = s.subscriptionAllowancePath(dbctx, model, tenantID)
	}
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "subscription path: %v", err)
	}

	if isSub && tier == monetarySubscriptionTier {
		return s.reserveMonetarySubscription(ctx, req, model, fingerprint, pre)
	}
	if isSub {
		// 窗口额度检查：consumed[本档]（滚动窗口内已用 token）+ 本次估算 ≤ 窗口额度，否则超限拒绝。
		consumed, err := s.subscriptionConsumed(dbctx, tenantID, refreshHours)
		if err != nil {
			return nil, status.Errorf(codes.Unavailable, "subscription consumed: %v", err)
		}
		if req.EstPromptTokens < 0 || estCompletion > math.MaxInt64-req.EstPromptTokens {
			return nil, status.Error(codes.InvalidArgument, "invalid subscription token estimate")
		}
		est := req.EstPromptTokens + estCompletion
		if quota < 0 || est > quota || consumed[tier] > quota-est {
			return &billingv1.ReserveResponse{Code: billingv1.ReserveCode_RESERVE_SUB_QUOTA, BalanceAfter: 0}, nil
		}
		// 落订阅额度 reserve 行：pre_quota=0、funding=subscription，不走 Lua/余额（额度按窗口涌现，非预扣）。
		row = &Bill{
			RequestID:          req.RequestId,
			ReserveFingerprint: &fingerprint,
			Phase:              PhaseReserve,
			Status:             StatusPending,
			TenantID:           tenantID,
			APIKeyID:           uint64(req.ApiKeyId),
			Model:              req.Model,
			Funding:            FundingSubscription,
			PreQuota:           0,
			ReservedTokens:     &est,
			ReservedTier:       &tier,
			InPriceCent:        &inC,
			OutPriceCent:       &outC,
			CreatedAt:          time.Now(),
		}
		reserveAttribution(row, req)
		if req.ProviderId > 0 {
			pid := uint64(req.ProviderId)
			row.ProviderID = &pid
		}
		// 落订阅额度 reserve 行 + 同事务 outbox 事件（M10：金额 0、funding=subscription）。
		if err := s.assignBillID(s.db, row); err != nil {
			return nil, status.Errorf(codes.Unavailable, "reserve id: %v", err)
		}
		if err := s.db.WithContext(dbctx).Transaction(func(tx *gorm.DB) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := tx.Create(row).Error; err != nil {
				return err
			}
			return insertOutbox(tx, newBillingEvent(row, 0, PhaseReserve))
		}); err != nil {
			if isDupKey(err) {
				if r2, e2 := s.getReserve(dbctx, req.RequestId); e2 == nil && r2 != nil {
					if err := verifyReserveReplayWithContext(ctx, r2, req); err != nil {
						return nil, err
					}
					bal, err := s.balanceOrEnsure(ctx, tenantID)
					if err != nil {
						return nil, status.Errorf(codes.Unavailable, "balance lookup: %v", err)
					}
					return &billingv1.ReserveResponse{Code: reserveReplayCode(ctx), BillId: int64(r2.ID), BalanceAfter: bal}, nil
				}
			}
			return nil, status.Errorf(codes.Unavailable, "reserve insert: %v", err)
		}
		bal, err := s.balanceOrEnsure(ctx, tenantID)
		if err != nil {
			return nil, status.Errorf(codes.Unavailable, "balance lookup: %v", err)
		}
		return &billingv1.ReserveResponse{Code: billingv1.ReserveCode_RESERVE_OK, BillId: int64(row.ID), BalanceAfter: bal}, nil
	}

	if s.batch != nil {
		return s.reserveBatched(ctx, req, tenantID, pre, inC, outC, fingerprint)
	}

	// Subscription reserves do not debit Redis and need no compensation lock.
	// Acquire only for the balance path, then recheck the authoritative row.
	conn, unlock, err := s.lockReserveRequest(ctx, req.RequestId)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "reserve lock: %v", err)
	}
	defer unlock()
	originalDB := s.cash.root
	dbctx, cancelSQL := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancelSQL()
	locked := *s
	locked.db = s.db.Session(&gorm.Session{NewDB: true}).WithContext(dbctx)
	locked.db.Statement.ConnPool = conn
	s = &locked
	if row, err := s.getReserve(dbctx, req.RequestId); err != nil {
		return nil, status.Errorf(codes.Unavailable, "reserve lookup: %v", err)
	} else if row != nil {
		if err := verifyReserveReplayWithContext(ctx, row, req); err != nil {
			return nil, err
		}
		bal, _ := s.getBalance(ctx, tenantID)
		return &billingv1.ReserveResponse{Code: reserveReplayCode(ctx), BillId: int64(row.ID), BalanceAfter: bal}, nil
	}
	// No durable reserve exists. A remaining guard belongs to an interrupted
	// attempt and may already have been refunded by a projection rebuild.
	if err := s.repairOrphanGuard(dbctx, tenantID, ReqGuardKey(req.RequestId)); err != nil {
		return nil, status.Errorf(codes.Unavailable, "reserve recovery: %v", err)
	}
	// Another committed refund may have failed to update Redis. Never spend
	// that stale projection before restoring the authoritative ledger.
	if err := s.requireCashMatch(dbctx, tenantID); err != nil {
		return nil, status.Errorf(codes.Unavailable, "reserve cash projection: %v", err)
	}

	// 有标价但整数除法把预扣打成 0 时，至少预扣 1 分。
	// 否则 0 余额也能预扣成功，事后补扣又可能把账单卡在 pending。
	// 两边价格都是 0 的免费模型保持 0，不凭空收费。
	if pre == 0 && (inC > 0 || outC > 0) {
		pre = 1
	}

	// 2) Redis Lua 原子扣减（余额路径）
	owner := rand.Text()
	res, err := s.runCashLua(ctx, reserveLua, []string{BalanceKey(tenantID), ReqGuardKey(req.RequestId)}, pre, owner)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "reserve lua: %v", err)
	}
	code, bal := parseReserveResult(res)
	if code == -1 {
		return &billingv1.ReserveResponse{Code: billingv1.ReserveCode_RESERVE_INSUFFICIENT, BalanceAfter: bal}, nil
	}

	// 3) 落 reserve 行
	row = &Bill{
		RequestID:          req.RequestId,
		ReserveFingerprint: &fingerprint,
		Phase:              PhaseReserve,
		Status:             StatusPending,
		TenantID:           tenantID,
		APIKeyID:           uint64(req.ApiKeyId),
		Model:              req.Model,
		Funding:            FundingBalance,
		PreQuota:           pre,
		InPriceCent:        &inC,
		OutPriceCent:       &outC,
		CreatedAt:          time.Now(),
	}
	reserveAttribution(row, req)
	if req.ProviderId > 0 {
		pid := uint64(req.ProviderId)
		row.ProviderID = &pid
	}
	if s.batch != nil {
		if code == 2 {
			return s.replayBatchedReserve(ctx, req, bal)
		}
		if err := s.batch.enqueueReserve(s.db, row, pre); err != nil {
			return nil, status.Errorf(codes.Unavailable, "reserve batch: %v", err)
		}
		return &billingv1.ReserveResponse{Code: billingv1.ReserveCode_RESERVE_OK, BillId: int64(row.ID), BalanceAfter: bal}, nil
	}
	if err := s.db.WithContext(dbctx).Transaction(func(tx *gorm.DB) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := tx.Create(row).Error; err != nil {
			return err
		}
		if err := addLedgerBalance(tx, tenantID, -pre); err != nil {
			return err
		}
		return insertOutbox(tx, newBillingEvent(row, pre, PhaseReserve))
	}); err != nil {
		if isDupKey(err) {
			if r2, e2 := s.getReserve(dbctx, req.RequestId); e2 == nil && r2 != nil {
				if err := verifyReserveReplayWithContext(ctx, r2, req); err != nil {
					if _, recoveryErr := s.rebuildCash(dbctx, tenantID, ReqGuardKey(req.RequestId), owner); recoveryErr != nil {
						return nil, status.Errorf(codes.Unavailable, "reserve conflict recovery: %v", recoveryErr)
					}
					return nil, err
				}
				return &billingv1.ReserveResponse{Code: reserveReplayCode(ctx), BillId: int64(r2.ID), BalanceAfter: bal}, nil
			}
		}
		// Even a failed COMMIT may have reached MySQL. A broken connection also
		// loses its session lock, allowing a replay to commit. Reacquire on a
		// healthy connection and inspect the ledger before refunding anything.
		unlock()
		s.cash.release()
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		recovery, cashRelease, cashErr := NewStore(originalDB, s.rdb).lockCash(cleanup, tenantID)
		if cashErr != nil {
			return nil, status.Errorf(codes.Unavailable, "reserve insert: %v; cash recovery: %v", err, cashErr)
		}
		defer cashRelease()
		recoveryConn, recoveryUnlock, lockErr := recovery.lockReserveRequest(cleanup, req.RequestId)
		if lockErr != nil {
			return nil, status.Errorf(codes.Unavailable, "reserve insert: %v; recovery lock: %v", err, lockErr)
		}
		defer recoveryUnlock()
		recovery.db = originalDB.Session(&gorm.Session{NewDB: true}).WithContext(cleanup)
		recovery.db.Statement.ConnPool = recoveryConn
		persisted, lookupErr := recovery.getReserve(cleanup, req.RequestId)
		if lookupErr != nil {
			return nil, status.Errorf(codes.Unavailable, "reserve insert: %v; recovery lookup: %v", err, lookupErr)
		}
		if persisted != nil {
			return nil, status.Errorf(codes.Unavailable, "reserve insert: %v", err)
		}
		if _, cErr := recovery.rebuildCash(cleanup, tenantID, ReqGuardKey(req.RequestId), owner); cErr != nil {
			return nil, status.Errorf(codes.Unavailable, "reserve insert: %v; compensate: %v", err, cErr)
		}
		return nil, status.Errorf(codes.Unavailable, "reserve insert: %v", err)
	}
	return &billingv1.ReserveResponse{Code: billingv1.ReserveCode_RESERVE_OK, BillId: int64(row.ID), BalanceAfter: bal}, nil
}

func (s *Store) replayBatchedReserve(ctx context.Context, req *billingv1.ReserveRequest, bal int64) (*billingv1.ReserveResponse, error) {
	row := s.batch.copyReserve(req.RequestId)
	if row == nil {
		var err error
		row, err = s.lookupReserve(ctx, req.RequestId)
		if err != nil {
			return nil, status.Errorf(codes.Unavailable, "reserve lookup: %v", err)
		}
	}
	if row == nil {
		return nil, status.Error(codes.Unavailable, "reserve batch replay missed")
	}
	if err := verifyReserveReplayWithContext(ctx, row, req); err != nil {
		return nil, err
	}
	return &billingv1.ReserveResponse{Code: reserveReplayCode(ctx), BillId: int64(row.ID), BalanceAfter: bal}, nil
}

// compensateReserve 在 reserve 行插入失败后恢复 Redis。guard 不匹配时不动余额。
func (s *Store) compensateReserve(ctx context.Context, tenantID uint64, requestID string, pre int64, owner string) (bool, error) {
	res, err := s.runCashLua(ctx, compensateLua, []string{BalanceKey(tenantID), ReqGuardKey(requestID)}, pre, owner)
	if err != nil {
		return false, err
	}
	return toInt64(res) == 1, nil
}

// subscriptionAllowancePath 判定请求是否走订阅额度（M9）。返回 isSub=true 时 refreshHours/tier/quota
// 为当前套餐的窗口参数。额度判定：有 active 且 recurring 订阅、套餐有效、该档在套餐额度内。
// 免费档/无标签模型（不限量）、无订阅、订阅停用 → isSub=false（余额路径）。
func (s *Store) subscriptionAllowancePath(ctx context.Context, model *Model, tenantID uint64) (isSub bool, refreshHours int, tier string, quota int64, err error) {
	tier = TierFromTags(model.TagsList())
	sub, err := s.GetActiveSubscription(ctx, tenantID)
	if err != nil || sub == nil {
		return false, 0, "", 0, err
	}
	if sub.PlanType != PlanTypeRecurring {
		return false, 0, tier, 0, nil
	}
	p, err := s.GetPlan(ctx, sub.PlanID)
	if err != nil || p == nil {
		return false, 0, tier, 0, err
	}
	allowed, scopeErr := p.allowsModel(model.ModelID)
	if scopeErr != nil {
		return false, 0, tier, 0, scopeErr
	}
	if !allowed {
		return false, 0, tier, 0, nil
	}
	if p.WindowQuotaCent > 0 || p.WeekQuotaCent > 0 || p.CycleQuotaCent > 0 {
		return true, p.RefreshHours, monetarySubscriptionTier, p.WindowQuotaCent, nil
	}
	if p.Status != 0 || tier == "" || tier == "免费" {
		return false, 0, "", 0, nil
	}
	return true, p.RefreshHours, tier, p.TierQuotaFor(tier), nil
}

// GetBalance 查租户当前余额（Redis 投影；权威口径是 MySQL 账本）。
func (s *Store) GetBalance(ctx context.Context, tenantID uint64) (int64, error) {
	return s.balanceOrEnsure(ctx, tenantID)
}

// balanceOrEnsure distinguishes a missing projection from a real zero balance.
// ensureBalanceKey takes the cash lock and rechecks before rebuilding.
func (s *Store) balanceOrEnsure(ctx context.Context, tenantID uint64) (int64, error) {
	value, err := s.rdb.Get(ctx, BalanceKey(tenantID)).Int64()
	if !errors.Is(err, goredis.Nil) {
		return value, err
	}
	if err := s.ensureBalanceKey(ctx, tenantID); err != nil {
		return 0, fmt.Errorf("billing: ensure balance key for tenant %d: %w", tenantID, err)
	}
	value, err = s.rdb.Get(ctx, BalanceKey(tenantID)).Int64()
	if errors.Is(err, goredis.Nil) {
		// 批量窗口跳过补种（ErrLedgerBehind 吞掉）后仍可能缺键：带上下文
		// 上抛（裸 redis: nil 不可判读），调用方按 Unavailable 重试。
		return 0, fmt.Errorf("billing: balance key missing for tenant %d after ensure", tenantID)
	}
	return value, err
}

// EnsureBalanceKeys 启动时为活跃租户补建缺失的余额投影。
func (s *Store) EnsureBalanceKeys(ctx context.Context) error {
	var tenants []Tenant
	if err := s.db.WithContext(ctx).Find(&tenants).Error; err != nil {
		return err
	}
	for _, t := range tenants {
		if t.Status != 0 {
			continue
		}
		n, err := s.rdb.Exists(ctx, BalanceKey(t.ID)).Result()
		if err != nil {
			return err
		}
		if n == 0 {
			// Redis 没有这份余额，用 MySQL 账单合计回填。大约五秒内还没写入的扣款就少了。
			if err := s.ensureBalanceKey(ctx, t.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) ensureBalanceKey(ctx context.Context, tenant uint64) error {
	locked, release, err := s.lockCash(ctx, tenant)
	if err != nil {
		return err
	}
	defer release()
	// A reserve or another startup may have restored it while we waited.
	n, err := s.rdb.Exists(ctx, BalanceKey(tenant)).Result()
	if err != nil || n != 0 {
		return err
	}
	_, err = locked.rebuildCash(locked.cashSQLContext(), tenant, "", "")
	if errors.Is(err, ErrLedgerBehind) {
		return nil // 批量窗口：等 flush/下一笔 Reserve 补种，不在此复活旧列
	}
	return err
}

// ---------- 用量上报 / 结算 / 退款 / 密钥校验 ----------

// Zero is the legacy omitted bill ID. A supplied ID must refer to the
// reserve selected by request ID, including on idempotent replays.
func validateReserveBillID(id int64, row *Bill) error {
	if id != 0 && (id < 0 || uint64(id) != row.ID) {
		return status.Error(codes.FailedPrecondition, "bill id does not match request")
	}
	return nil
}

// ReportUsage 上报实际用量：把 usage_reported_at（持久 marker）+ token 数写进 reserve 行。
// 幂等：锁定 reserve 行，重复同值无副作用；首次写入后拒绝覆盖用量和上游。
// marker 表示已持久化用量，可用于补结算；没有 marker 不能证明上游未执行或未计费，
// 因此不能仅凭 marker 缺失推断可以退款。
// M10：UPDATE 与 outbox usage 事件同一事务提交。
func (s *Store) ReportUsage(ctx context.Context, req *billingv1.ReportUsageRequest) error {
	if req.ProviderId < 0 || req.PromptTokens < 0 || req.CompletionTokens < 0 {
		return status.Error(codes.InvalidArgument, "negative provider or token count")
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row Bill
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("request_id = ? AND phase = ?", req.RequestId, PhaseReserve).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return status.Errorf(codes.NotFound, "reserve row not found: %s", req.RequestId)
			}
			return err
		}
		if err := validateReserveBillID(req.BillId, &row); err != nil {
			return err
		}
		providerMatches := req.ProviderId == 0 || (row.ProviderID != nil && *row.ProviderID == uint64(req.ProviderId))
		if row.UsageReportedAt != nil {
			if providerMatches && row.PromptTokens != nil && *row.PromptTokens == req.PromptTokens && row.CompletionTokens != nil && *row.CompletionTokens == req.CompletionTokens {
				return nil
			}
			return status.Error(codes.FailedPrecondition, "usage already recorded with different values")
		}
		if row.Status != StatusPending {
			return status.Error(codes.FailedPrecondition, "reserve is no longer pending")
		}
		updates := map[string]any{"prompt_tokens": req.PromptTokens, "completion_tokens": req.CompletionTokens, "usage_reported_at": time.Now()}
		if req.ProviderId > 0 {
			var provider Provider
			if err := tx.First(&provider, uint64(req.ProviderId)).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return status.Error(codes.InvalidArgument, "unknown provider")
				}
				return err
			}
			id := provider.ID
			row.ProviderID = &id
			updates["provider_id"] = id
		}
		if err := tx.Model(&row).Updates(updates).Error; err != nil {
			return err
		}
		// 同事务 outbox usage 事件（M10）：金额 0，token 用上报值。
		ev := newBillingEvent(&row, 0, PhaseUsage)
		ev.PromptTokens = &req.PromptTokens
		ev.CompletionTokens = &req.CompletionTokens
		return insertOutbox(tx, ev)
	})
	if err != nil {
		if status.Code(err) != codes.Unknown {
			return err
		}
		return status.Errorf(codes.Unavailable, "report usage: %v", err)
	}
	return nil
}

// Settle 结算：pending → settled。按实际用量与预扣算 delta，Redis 恰好冲正一次，落 settle 行。
// 幂等：settle 行撞唯一索引 no-op；delta guard 保证 Redis 只应用一次。
func (s *Store) Settle(ctx context.Context, req *billingv1.SettleRequest) (*billingv1.SettleResponse, error) {
	row, err := s.getReserve(ctx, req.RequestId)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, status.Errorf(codes.NotFound, "reserve row not found: %s", req.RequestId)
	}
	if err := validateReserveBillID(req.BillId, row); err != nil {
		return nil, err
	}
	locked, release, err := s.lockCash(ctx, row.TenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	// Existing bills must remain finalizable after a tenant is disabled.
	locked.cash.allowDisabledTerminal = true
	resp, terminalErr := locked.settleCash(locked.cashSQLContext(), req)
	var repairFailure *terminalProjectionRepairFailure
	if errors.As(terminalErr, &repairFailure) {
		release()
		return nil, s.recoverTerminalProjection(ctx, row.TenantID, req.RequestId, repairFailure)
	}
	return resp, terminalErr
}

type attachedUsage struct {
	prompt     int64
	completion int64
	provider   *uint64
}

func (s *Store) bindSettleUsage(ctx context.Context, row *Bill) (*attachedUsage, error) {
	usage, has := controlplane.SettleUsageFrom(ctx)
	if has && (usage.Prompt < 0 || usage.Completion < 0 || usage.Provider < 0) {
		return nil, status.Error(codes.InvalidArgument, "negative provider or token count")
	}
	complete := row.UsageReportedAt != nil && row.PromptTokens != nil && row.CompletionTokens != nil
	if complete {
		if !has {
			return nil, nil
		}
		providerMatches := usage.Provider == 0 || (row.ProviderID != nil && *row.ProviderID == uint64(usage.Provider))
		if providerMatches && *row.PromptTokens == usage.Prompt && *row.CompletionTokens == usage.Completion {
			return nil, nil
		}
		return nil, status.Error(codes.FailedPrecondition, "usage already recorded with different values")
	}
	if !has {
		return nil, status.Errorf(codes.FailedPrecondition, "usage not reported: %s", row.RequestID)
	}
	attached := &attachedUsage{prompt: usage.Prompt, completion: usage.Completion}
	if usage.Provider > 0 && (row.ProviderID == nil || *row.ProviderID != uint64(usage.Provider)) {
		var provider Provider
		if err := s.db.WithContext(ctx).First(&provider, uint64(usage.Provider)).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, status.Error(codes.InvalidArgument, "unknown provider")
			}
			return nil, err
		}
		id := provider.ID
		attached.provider = &id
		row.ProviderID = &id
	}
	row.PromptTokens = &attached.prompt
	row.CompletionTokens = &attached.completion
	return attached, nil
}

func markReserveSettled(tx *gorm.DB, requestID string, usage *attachedUsage) (int64, error) {
	q := tx.Model(&Bill{}).Where("request_id = ? AND phase = ? AND status = ?", requestID, PhaseReserve, StatusPending)
	var res *gorm.DB
	if usage == nil {
		res = q.Update("status", StatusSettled)
	} else {
		updates := map[string]any{
			"status":            StatusSettled,
			"prompt_tokens":     usage.prompt,
			"completion_tokens": usage.completion,
			"usage_reported_at": time.Now(),
		}
		if usage.provider != nil {
			updates["provider_id"] = *usage.provider
		}
		res = q.Updates(updates)
	}
	return res.RowsAffected, res.Error
}

func addLedgerBalance(tx *gorm.DB, tenantID uint64, delta int64) error {
	if delta == 0 {
		return nil
	}
	return tx.Model(&Tenant{}).Where("id = ?", tenantID).
		Update("ledger_balance", gorm.Expr("ledger_balance + ?", delta)).Error
}

func (s *Store) settleCash(ctx context.Context, req *billingv1.SettleRequest) (*billingv1.SettleResponse, error) {
	lookupStart := time.Now()
	row, err := s.getReserve(ctx, req.RequestId)
	metrics.RequestHop("settle_lookup", time.Since(lookupStart))
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, status.Errorf(codes.NotFound, "reserve row not found: %s", req.RequestId)
	}
	if row.Status == StatusReversed {
		// 已冲正：结算 no-op（账已退，不能再结）
		return &billingv1.SettleResponse{Settled: false}, nil
	}
	if row.Status == StatusSettled {
		if delta, ok := s.batchSettledDelta(req.RequestId); ok {
			bal, err := s.getBalance(ctx, row.TenantID)
			if err != nil {
				return nil, err
			}
			return &billingv1.SettleResponse{Settled: true, DeltaQuota: delta, BalanceAfter: bal}, nil
		}
		var settled Bill
		if err := s.db.WithContext(ctx).Where("request_id = ? AND phase = ?", req.RequestId, PhaseSettle).First(&settled).Error; err != nil {
			return nil, err
		}
		bal, err := s.getBalance(ctx, row.TenantID)
		if err != nil {
			return nil, err
		}
		return &billingv1.SettleResponse{Settled: true, DeltaQuota: *settled.DeltaQuota, BalanceAfter: bal}, nil
	}
	attached, err := s.bindSettleUsage(ctx, row)
	if err != nil {
		return nil, err
	}
	if err := s.cashMutationAllowed(); err != nil {
		return nil, err
	}

	// M9 订阅额度：token 已在 reserve 时消耗（额度按窗口涌现），settle 不产生任何钱。
	// actual=0/delta=0 → applyDelta(0) 是 no-op（settle.lua 既不改余额也不退回）。
	if row.Funding == FundingSubscription {
		actual, delta := int64(0), int64(0)
		bal, _, err := s.settleRedis(ctx, row.TenantID, req.RequestId, 0)
		if err != nil {
			return nil, err
		}
		settleRow := &Bill{
			RequestID:        req.RequestId,
			Phase:            PhaseSettle,
			Status:           StatusSettled,
			TenantID:         row.TenantID,
			APIKeyID:         row.APIKeyID,
			ActorSubjectID:   row.ActorSubjectID,
			Source:           row.Source,
			ProviderID:       row.ProviderID,
			Model:            row.Model,
			Funding:          FundingSubscription,
			PreQuota:         0,
			ActualQuota:      &actual,
			DeltaQuota:       &delta,
			PromptTokens:     row.PromptTokens,
			CompletionTokens: row.CompletionTokens,
			InPriceCent:      row.InPriceCent,
			OutPriceCent:     row.OutPriceCent,
			CreatedAt:        time.Now(),
		}
		// 落 settle 行 + 推进 reserve 状态 + 同事务 outbox 事件（M10：金额 0、funding=subscription）。
		if err := s.assignBillID(s.db, settleRow); err != nil {
			return nil, status.Errorf(codes.Unavailable, "settle id: %v", err)
		}
		if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(settleRow).Error; err != nil && !isDupKey(err) {
				return err
			}
			if _, err := markReserveSettled(tx, req.RequestId, attached); err != nil {
				return err
			}
			return insertOutbox(tx, newBillingEvent(settleRow, 0, PhaseSettle))
		}); err != nil {
			if repairErr := s.repairOrphanGuard(ctx, row.TenantID, DeltaGuardKey(req.RequestId)); repairErr != nil {
				return nil, &terminalProjectionRepairFailure{operation: "settle insert", cause: err, repair: repairErr}
			}
			return nil, status.Errorf(codes.Unavailable, "settle insert: %v", err)
		}
		return &billingv1.SettleResponse{Settled: true, DeltaQuota: 0, BalanceAfter: bal}, nil
	}

	// 用 reserve 时快照的目录价算实际（改价不影响历史账单）；快照缺失（legacy 行）回查目录。
	inC, outC, err := s.priceSnapshot(ctx, row)
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "settle price: %v", err)
	}
	actual, err := quota.CostCentChecked(*row.PromptTokens, *row.CompletionTokens, inC, outC)
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "invalid settlement cost: %v", err)
	}
	delta := actual - row.PreQuota

	bal, applied, err := s.settleRedis(ctx, row.TenantID, req.RequestId, delta)
	if err != nil {
		return nil, err
	}
	// 账本 actual 记实际从钱包收走的金额（预扣 + 本次 Redis 变动），与投影一致。
	// 标价高于能收的部分记在 error_code，账单仍结清，对账不会反复撞同一条 pending。
	collected := row.PreQuota + applied
	if collected < 0 {
		collected = 0
	}
	shortfall := actual - collected
	if shortfall < 0 {
		shortfall = 0
	}
	actual = collected
	delta = applied

	settleRow := &Bill{
		RequestID:        req.RequestId,
		Phase:            PhaseSettle,
		Status:           StatusSettled,
		TenantID:         row.TenantID,
		APIKeyID:         row.APIKeyID,
		ActorSubjectID:   row.ActorSubjectID,
		Source:           row.Source,
		ProviderID:       row.ProviderID,
		Model:            row.Model,
		Funding:          row.Funding,
		PreQuota:         row.PreQuota,
		ActualQuota:      &actual,
		DeltaQuota:       &delta,
		PromptTokens:     row.PromptTokens,
		CompletionTokens: row.CompletionTokens,
		InPriceCent:      &inC,
		OutPriceCent:     &outC,
		CreatedAt:        time.Now(),
	}
	if shortfall > 0 {
		settleRow.ErrorCode = fmt.Sprintf("shortfall:%d", shortfall)
	}
	queueStart := time.Now()
	queued := s.batch != nil && s.batch.queueSettle(row, settleRow, delta)
	metrics.RequestHop("settle_queue", time.Since(queueStart))
	if queued {
		return &billingv1.SettleResponse{Settled: true, DeltaQuota: delta, BalanceAfter: bal}, nil
	}
	if err := s.assignBillID(s.db, settleRow); err != nil {
		return nil, status.Errorf(codes.Unavailable, "settle id: %v", err)
	}
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(settleRow).Error; err != nil && !isDupKey(err) {
			return err
		}
		// 状态推进：只有 pending 才允许 → settled（并发/重试时 second 次 RowsAffected=0 也无妨）
		rows, err := markReserveSettled(tx, req.RequestId, attached)
		if err != nil {
			return err
		}
		if rows == 1 {
			if err := addLedgerBalance(tx, row.TenantID, -delta); err != nil {
				return err
			}
		}
		return insertOutbox(tx, newBillingEvent(settleRow, delta, PhaseSettle))
	}); err != nil {
		// The delta has already changed Redis. Repair from committed ledger
		// while still holding the tenant lock, including the retry guard.
		if repairErr := s.repairOrphanGuard(ctx, row.TenantID, DeltaGuardKey(req.RequestId)); repairErr != nil {
			return nil, &terminalProjectionRepairFailure{operation: "settle insert", cause: err, repair: repairErr}
		}
		// A missing delta guard does not prove that Redis was unchanged.
		// Rebuild from committed SQL state while the tenant lock is held.
		// 批量窗口内跳过（哨兵）：Redis 活值即权威，重试负责后续收敛。
		if _, repairErr := s.rebuildCash(ctx, row.TenantID, "", ""); repairErr != nil && !errors.Is(repairErr, ErrLedgerBehind) {
			return nil, &terminalProjectionRepairFailure{operation: "settle insert", cause: err, repair: repairErr}
		}
		return nil, status.Errorf(codes.Unavailable, "settle insert: %v", err)
	}

	return &billingv1.SettleResponse{Settled: true, DeltaQuota: delta, BalanceAfter: bal}, nil
}

type terminalProjectionRepairFailure struct {
	operation string
	cause     error
	repair    error
}

func (e *terminalProjectionRepairFailure) Error() string {
	return fmt.Sprintf("%s: %v; projection repair: %v", e.operation, e.cause, e.repair)
}

// A lost SQL session cannot repair its own projection. Reacquire the tenant
// lock on a fresh session before reading the committed ledger or guard.
func (s *Store) recoverTerminalProjection(ctx context.Context, tenant uint64, requestID string, failure *terminalProjectionRepairFailure) error {
	recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	locked, release, err := s.lockCash(recovery, tenant)
	if err == nil {
		defer release()
		locked.cash.allowDisabledTerminal = true
		err = locked.repairOrphanGuard(locked.cashSQLContext(), tenant, DeltaGuardKey(requestID))
		if err == nil {
			if _, rErr := locked.rebuildCash(locked.cashSQLContext(), tenant, "", ""); rErr != nil && !errors.Is(rErr, ErrLedgerBehind) {
				err = rErr
			}
		}
	}
	if err != nil {
		return status.Errorf(codes.Unavailable, "%s; fresh projection repair: %v", failure.Error(), err)
	}
	return status.Errorf(codes.Unavailable, "%s: %v", failure.operation, failure.cause)
}

// Reverse 冲正/退款：pending → reversed，退回全部预扣。
// 幂等：delta guard 保证只退一次；状态守卫保证不重复推进。
func (s *Store) Reverse(ctx context.Context, req *billingv1.ReverseRequest) (*billingv1.ReverseResponse, error) {
	row, err := s.getReserve(ctx, req.RequestId)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, status.Errorf(codes.NotFound, "reserve row not found: %s", req.RequestId)
	}
	if err := validateReserveBillID(req.BillId, row); err != nil {
		return nil, err
	}
	locked, release, err := s.lockCash(ctx, row.TenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	// Existing bills must remain finalizable after a tenant is disabled.
	locked.cash.allowDisabledTerminal = true
	resp, terminalErr := locked.reverseCash(locked.cashSQLContext(), req)
	var repairFailure *terminalProjectionRepairFailure
	if errors.As(terminalErr, &repairFailure) {
		release()
		return nil, s.recoverTerminalProjection(ctx, row.TenantID, req.RequestId, repairFailure)
	}
	return resp, terminalErr
}

func (s *Store) reverseCash(ctx context.Context, req *billingv1.ReverseRequest) (*billingv1.ReverseResponse, error) {
	row, err := s.getReserve(ctx, req.RequestId)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, status.Errorf(codes.NotFound, "reserve row not found: %s", req.RequestId)
	}
	if row.Status == StatusSettled {
		// 已结算，钱按实际结清了，不再退
		return &billingv1.ReverseResponse{Reversed: false, RefundQuota: 0}, nil
	}
	if row.Status == StatusReversed {
		// 幂等重放
		return &billingv1.ReverseResponse{Reversed: true, RefundQuota: row.PreQuota}, nil
	}
	if s.batch != nil {
		tenantID, pre, kind := s.batch.takeReverse(req.RequestId)
		if kind == batchReverseSettled {
			return &billingv1.ReverseResponse{Reversed: false, RefundQuota: 0}, nil
		}
		if kind == batchReverseAlready {
			return &billingv1.ReverseResponse{Reversed: true, RefundQuota: pre}, nil
		}
		if kind == batchReverseDefer {
			return &billingv1.ReverseResponse{Reversed: true, RefundQuota: pre}, nil
		}
		if kind == batchReverseDrop {
			if _, _, err := s.applyDelta(ctx, tenantID, req.RequestId, -pre); err != nil {
				return nil, err
			}
			return &billingv1.ReverseResponse{Reversed: true, RefundQuota: pre}, nil
		}
	}
	if err := s.cashMutationAllowed(); err != nil {
		return nil, err
	}
	if err := s.repairOrphanGuard(ctx, row.TenantID, DeltaGuardKey(req.RequestId)); err != nil {
		return nil, err
	}
	if err := s.requireCashMatch(ctx, row.TenantID); err != nil {
		return nil, err
	}

	// 退回全部预扣：delta 语义「新余额 = 旧余额 - delta」，退款用负 delta（-pre）。
	if _, _, err := s.applyDelta(ctx, row.TenantID, req.RequestId, -row.PreQuota); err != nil {
		return nil, err
	}
	// 状态推进 + 同事务 outbox reverse 事件（M10：amount = -pre 退款）。
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&Bill{}).
			Where("request_id = ? AND phase = ? AND status = ?", req.RequestId, PhaseReserve, StatusPending).
			Update("status", StatusReversed)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			if err := addLedgerBalance(tx, row.TenantID, row.PreQuota); err != nil {
				return err
			}
		}
		return insertOutbox(tx, newBillingEvent(row, -row.PreQuota, PhaseReverse))
	}); err != nil {
		// Redis was changed before the SQL transaction. While the tenant lock
		// is still held, rebuild from the committed ledger and clear the delta
		// guard together so a retry cannot apply the old refund a second time.
		if repairErr := s.repairOrphanGuard(ctx, row.TenantID, DeltaGuardKey(req.RequestId)); repairErr != nil {
			return nil, &terminalProjectionRepairFailure{operation: "reverse update", cause: err, repair: repairErr}
		}
		// The guard may have disappeared after the refund changed Redis.
		// 批量窗口内跳过（哨兵）：Redis 活值即权威，重试负责后续收敛。
		if _, repairErr := s.rebuildCash(ctx, row.TenantID, "", ""); repairErr != nil && !errors.Is(repairErr, ErrLedgerBehind) {
			return nil, &terminalProjectionRepairFailure{operation: "reverse update", cause: err, repair: repairErr}
		}
		return nil, status.Errorf(codes.Unavailable, "reverse update: %v", err)
	}
	return &billingv1.ReverseResponse{Reversed: true, RefundQuota: row.PreQuota}, nil
}

// RebuildBalance 从账本重建 Redis 余额投影（M4 对账兜底）。
//
// 权威公式：balance = initial_quota
//   - Σ(pending reserve 行的 pre_quota)   // 在途预扣（还没 settle/reverse）
//   - Σ(settled settle 行的 actual_quota)  // 已结算的净消耗
//
// 为什么这样算：
//   - 已结算请求：reserve 预扣了 pre，settle 又冲正了 delta(=actual-pre)，净消耗 = actual；
//   - 已冲正请求：预扣退回，净消耗 0，不进入任何求和；
//   - 在途请求（预扣未结算）：钱已从 Redis 扣走，投影必须也减掉，否则补结算时会多退。
//
// 用途：收敛「Lua 已扣但落库失败」这类 Redis 与账本不一致的脏投影。
func (s *Store) RebuildBalance(ctx context.Context, tenantID uint64) (int64, error) {
	locked, release, err := s.lockCash(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	defer release()
	bal, err := locked.rebuildCash(locked.cashSQLContext(), tenantID, "", "")
	if errors.Is(err, ErrLedgerBehind) {
		// 批量落账窗口（reconciler RebuildAll / 观测路径都会走到这里）：
		// 跳过重建，返回 Redis 当前值（权威）；flush 落账后下一轮自然收敛。
		return locked.getBalance(locked.cashSQLContext(), tenantID)
	}
	return bal, err
}

// ValidateAPIKey 按 SHA-256 哈希查 key，校验状态与过期时间。
func (s *Store) validateAPIKeyAuthority(ctx context.Context, keyHash string) (*APIKey, error) {
	var row struct {
		APIKey
		SessionCount int64
	}
	q := s.db.WithContext(ctx).Table("api_keys").Select(`api_keys.*, CASE WHEN BINARY api_keys.name = BINARY ? THEN (SELECT COUNT(*) FROM portal_sessions JOIN portal_users ON portal_users.id = portal_sessions.user_id JOIN tenants session_tenant ON session_tenant.id = portal_users.tenant_id WHERE portal_sessions.api_key_id = api_keys.id AND portal_users.status = 0 AND session_tenant.status = 0 AND session_tenant.id = api_keys.tenant_id) ELSE 1 END AS session_count`, browserKeyName).
		Joins("JOIN tenants ON tenants.id = api_keys.tenant_id").
		Where("api_keys.key_hash = ? AND tenants.status = ?", keyHash, 0).
		Limit(1).Scan(&row)
	if q.Error != nil {
		return nil, q.Error
	}
	if q.RowsAffected == 0 || row.Status != 0 || (row.ExpiresAt != nil && time.Now().After(*row.ExpiresAt)) || row.SessionCount != 1 {
		return nil, nil
	}
	return &row.APIKey, nil
}

// ---------- 观测（Web 面板数据源，只读） ----------

// ListBills 分页查账单（默认 phase='reserve'，一请求一行）。面板用。
// phase="settle" 时查结算行（agent 展示精确扣费 ActualQuota 用）。
func (s *Store) ListBills(ctx context.Context, tenantID uint64, phase, status string, limit, offset int) ([]Bill, int64, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	if phase == "" {
		phase = PhaseReserve
	}
	q := s.db.WithContext(ctx).Model(&Bill{}).Where("phase = ?", phase)
	if tenantID > 0 {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []Bill
	if err := q.Order("id DESC").Limit(limit).Offset(offset).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// TenantStat 面板租户余额/消耗口径（账本权威 vs Redis 投影）。
type TenantStat struct {
	ID           uint64 `json:"id"`
	Name         string `json:"name"`
	InitialQuota int64  `json:"initial_quota"`
	Balance      int64  `json:"balance"`       // 账本口径：initial + Σtopups - Σpending - Σsettled
	RedisBalance int64  `json:"redis_balance"` // Redis 投影（live）
	Consistent   bool   `json:"consistent"`    // 两者是否一致（对账收敛观测点）
	Topups       int64  `json:"topups"`        // Σ入账流水（充值/订阅/退款）
	Settled      int64  `json:"settled"`
	Pending      int64  `json:"pending"`
	BillCount    int64  `json:"bill_count"`
	TodayBills   int64  `json:"today_bills"`
	TodaySettled int64  `json:"today_settled"`
}

// Overview 面板总览：逐租户账本/投影 + 全局汇总。
type Overview struct {
	Tenants []TenantStat `json:"tenants"`
	Totals  struct {
		Settled      int64 `json:"settled"`
		Pending      int64 `json:"pending"`
		Bills        int64 `json:"bills"`
		TodayBills   int64 `json:"today_bills"`
		TodaySettled int64 `json:"today_settled"`
	} `json:"totals"`
}

// OverviewStats 总览统计。余额口径与 RebuildBalance 一致（含 M7 的 Σtopups 正项）。
func (s *Store) OverviewStats(ctx context.Context) (*Overview, error) {
	var tenants []Tenant
	if err := s.db.WithContext(ctx).Find(&tenants).Error; err != nil {
		return nil, err
	}
	o := &Overview{Tenants: make([]TenantStat, 0, len(tenants))}
	dayAgo := time.Now().Add(-24 * time.Hour)
	for _, t := range tenants {
		var topups, settled, pending, billCount, todayBills, todaySettled int64
		if err := s.db.WithContext(ctx).Model(&Topup{}).
			Where("tenant_id = ?", t.ID).
			Select("COALESCE(SUM(amount),0)").Scan(&topups).Error; err != nil {
			return nil, err
		}
		if err := s.db.WithContext(ctx).Model(&Bill{}).
			Where("tenant_id = ? AND phase = ? AND status = ?", t.ID, PhaseSettle, StatusSettled).
			Select("COALESCE(SUM(actual_quota),0)").Scan(&settled).Error; err != nil {
			return nil, err
		}
		if err := s.db.WithContext(ctx).Model(&Bill{}).
			Where("tenant_id = ? AND phase = ? AND status = ?", t.ID, PhaseReserve, StatusPending).
			Select("COALESCE(SUM(pre_quota),0)").Scan(&pending).Error; err != nil {
			return nil, err
		}
		if err := s.db.WithContext(ctx).Model(&Bill{}).
			Where("tenant_id = ? AND phase = ?", t.ID, PhaseReserve).
			Select("COUNT(*)").Scan(&billCount).Error; err != nil {
			return nil, err
		}
		if err := s.db.WithContext(ctx).Model(&Bill{}).
			Where("tenant_id = ? AND phase = ? AND created_at >= ?", t.ID, PhaseReserve, dayAgo).
			Select("COUNT(*)").Scan(&todayBills).Error; err != nil {
			return nil, err
		}
		if err := s.db.WithContext(ctx).Model(&Bill{}).
			Where("tenant_id = ? AND phase = ? AND status = ? AND created_at >= ?", t.ID, PhaseSettle, StatusSettled, dayAgo).
			Select("COALESCE(SUM(actual_quota),0)").Scan(&todaySettled).Error; err != nil {
			return nil, err
		}

		balance, err := checkedLedgerBalance(t.InitialQuota, topups, pending, settled)
		if err != nil {
			return nil, fmt.Errorf("tenant %d: %w", t.ID, err)
		}
		redisBal, _ := s.getBalance(ctx, t.ID)
		o.Tenants = append(o.Tenants, TenantStat{
			ID: t.ID, Name: t.Name, InitialQuota: t.InitialQuota,
			Balance: balance, RedisBalance: redisBal, Consistent: balance == redisBal,
			Topups: topups, Settled: settled, Pending: pending, BillCount: billCount,
			TodayBills: todayBills, TodaySettled: todaySettled,
		})
		o.Totals.Settled += settled
		o.Totals.Pending += pending
		o.Totals.Bills += billCount
		o.Totals.TodayBills += todayBills
		o.Totals.TodaySettled += todaySettled
	}
	return o, nil
}

// applyDelta 在 Redis 上恰好应用一次 delta（Settle 与 Reverse 共用，互斥）。
// applied 是实际改动的金额：补扣不足时小于请求的 delta，且余额不会变成负数。
func (s *Store) applyDelta(ctx context.Context, tenantID uint64, requestID string, delta int64) (int64, int64, error) {
	res, err := s.runCashLua(ctx, settleLua, []string{BalanceKey(tenantID), DeltaGuardKey(requestID)}, delta)
	if err != nil {
		return 0, 0, status.Errorf(codes.Unavailable, "delta lua: %v", err)
	}
	code, bal, applied := parseLuaTriple(res)
	if code == -1 {
		return 0, 0, status.Errorf(codes.FailedPrecondition, "balance would go negative: tenant=%d delta=%d", tenantID, delta)
	}
	return bal, applied, nil
}

// 标记还在时先不动钱。调用方按原路径用账本把 Redis 拨回，再结算一次。
const settleOrphanProbeLua = `
local guard_now = redis.call('GET', KEYS[2])
if guard_now then return {-2, 0, 0} end
`

func (s *Store) applyDeltaUnlessOrphan(ctx context.Context, tenantID uint64, requestID string, delta int64) (int64, int64, bool, error) {
	res, err := s.runCashLua(ctx, settleOrphanProbeLua+settleLua, []string{BalanceKey(tenantID), DeltaGuardKey(requestID)}, delta)
	if err != nil {
		return 0, 0, false, status.Errorf(codes.Unavailable, "delta lua: %v", err)
	}
	code, bal, applied := parseLuaTriple(res)
	if code == -2 {
		return 0, 0, true, nil
	}
	if code == -1 {
		return 0, 0, false, status.Errorf(codes.FailedPrecondition, "balance would go negative: tenant=%d delta=%d", tenantID, delta)
	}
	return bal, applied, false, nil
}

// settleRedis 在内存里还有未刷出的账时，把「标记是否存在」和扣差额合成一次 Redis。
// 标记已经存在时，仍先按账本拨回，再扣一次，和原来的两步相同。
func (s *Store) settleRedis(ctx context.Context, tenantID uint64, requestID string, delta int64) (int64, int64, error) {
	guard := DeltaGuardKey(requestID)
	if s.batch != nil && s.batch.behind(tenantID) {
		luaStart := time.Now()
		bal, applied, orphan, err := s.applyDeltaUnlessOrphan(ctx, tenantID, requestID, delta)
		metrics.RequestHop("settle_lua", time.Since(luaStart))
		if err != nil || !orphan {
			return bal, applied, err
		}
		guardStart := time.Now()
		if err := s.repairOrphanGuard(ctx, tenantID, guard); err != nil {
			return 0, 0, err
		}
		metrics.RequestHop("settle_guard", time.Since(guardStart))
		return s.applyDelta(ctx, tenantID, requestID, delta)
	}
	guardStart := time.Now()
	if err := s.repairOrphanGuard(ctx, tenantID, guard); err != nil {
		return 0, 0, err
	}
	metrics.RequestHop("settle_guard", time.Since(guardStart))
	matchStart := time.Now()
	if err := s.requireCashMatch(ctx, tenantID); err != nil {
		return 0, 0, err
	}
	metrics.RequestHop("settle_match", time.Since(matchStart))
	luaStart := time.Now()
	bal, applied, err := s.applyDelta(ctx, tenantID, requestID, delta)
	metrics.RequestHop("settle_lua", time.Since(luaStart))
	return bal, applied, err
}

// ---------- 内部 helpers ----------

// priceSnapshot 返回结算用的目录价：优先 reserve 时快照；缺失（旧数据）回查目录。
func (s *Store) priceSnapshot(ctx context.Context, row *Bill) (int64, int64, error) {
	if row.InPriceCent != nil && row.OutPriceCent != nil {
		return *row.InPriceCent, *row.OutPriceCent, nil
	}
	m, err := s.GetModelByModelID(ctx, row.Model)
	if err != nil {
		return 0, 0, err
	}
	if m == nil {
		return 0, 0, fmt.Errorf("model %q no longer in catalog", row.Model)
	}
	return m.InputPriceCent, m.OutputPriceCent, nil
}

func (s *Store) batchSettledDelta(requestID string) (int64, bool) {
	if s.batch == nil {
		return 0, false
	}
	return s.batch.settledView(requestID)
}

func (s *Store) getReserve(ctx context.Context, requestID string) (*Bill, error) {
	if s.batch != nil {
		if row := s.batch.copyReserve(requestID); row != nil {
			return row, nil
		}
	}
	return s.lookupReserve(ctx, requestID)
}

func (s *Store) lookupReserve(ctx context.Context, requestID string) (*Bill, error) {
	var row Bill
	result := s.db.WithContext(ctx).
		Where("request_id = ? AND phase = ?", requestID, PhaseReserve).
		Order("id ASC").Limit(1).Find(&row)
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected == 0 {
		return nil, nil
	}
	return &row, nil
}

func (s *Store) getBalance(ctx context.Context, tenantID uint64) (int64, error) {
	v, err := s.rdb.Get(ctx, BalanceKey(tenantID)).Int64()
	if errors.Is(err, goredis.Nil) {
		return 0, nil
	}
	return v, err
}

// parseReserveResult 解析 Lua 返回 {code, balance}。
func parseReserveResult(res any) (int64, int64) {
	code, bal, _ := parseLuaTriple(res)
	return code, bal
}

// parseLuaTriple 解析 Lua 返回 {code, balance} 或 {code, balance, extra}。
func parseLuaTriple(res any) (int64, int64, int64) {
	arr, ok := res.([]any)
	if !ok || len(arr) < 2 {
		return 0, 0, 0
	}
	extra := int64(0)
	if len(arr) > 2 {
		extra = toInt64(arr[2])
	}
	return toInt64(arr[0]), toInt64(arr[1]), extra
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int32:
		return int64(n)
	case float64:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

// isDupKey 判断是否 MySQL 唯一键冲突（1062）。
func isDupKey(err error) bool {
	if err == nil {
		return false
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1062 {
		return true
	}
	return errors.Is(err, gorm.ErrDuplicatedKey)
}
