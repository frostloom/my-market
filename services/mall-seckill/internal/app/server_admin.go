package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// PromotionAdminSource is the management capability. It is deliberately separate
// from Service's read-only Buy dependencies so admin SQL never enters the buy hot
// path and Buy keeps its Redis+producer-only architecture.
type PromotionAdminSource interface {
	ConfigurePromotion(context.Context, uint64, uint64, store.PromotionConfig, string) (*store.ActivityRow, error)
	StopPromotion(context.Context, uint64, uint64, time.Time) error
	ListManagedPromotions(context.Context, uint64, int, uint64) ([]store.ManagedPromotionView, error)
	GetManagedPromotion(context.Context, uint64) (*store.ManagedPromotionView, error)
	ListFailedManagedCreates(context.Context, uint64, int) ([]store.FailedManagedCreate, error)
	RequeueManagedCreateKind(context.Context, string, uint64, uint64, string, string) error
}

var _ PromotionAdminSource = (*store.Store)(nil)

// adminServer adds the management RPCs to the existing business server. Admin
// methods are only reachable when an explicit source + control token were
// injected; otherwise they fail closed with 503 and never touch SQL.
type adminServer struct {
	grpcServer
	admin        PromotionAdminSource
	controlToken string
	clock        func() time.Time
}

// NewGRPCServerWithAdmin returns a server with the management capability. The
// existing NewGRPCServer stays source-compatible and reports admin 503.
func NewGRPCServerWithAdmin(svc *Service, admin PromotionAdminSource, controlToken string, clock func() time.Time) mallv1.SeckillServiceServer {
	if clock == nil {
		clock = time.Now
	}
	return &adminServer{grpcServer: grpcServer{svc: svc}, admin: admin, controlToken: controlToken, clock: clock}
}

func (s *adminServer) adminReady(ctx context.Context) error {
	// Each admin method self-checks exactly one control token BEFORE any SQL
	// dependency or local action. bufconn without the interceptor must also fail.
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get(controlplane.MetadataKey)
	if len(values) != 1 || !controlplane.Valid(values[0], s.controlToken) {
		return status.Error(codes.Unauthenticated, "control plane token required")
	}
	if s.admin == nil {
		return mallerr.ToGRPC(unavailable("管理接口未配置"))
	}
	return nil
}

func adminID(v uint64) error {
	if v == 0 || v > maxExactID {
		return invalid("ID 不在精确整数范围")
	}
	return nil
}

func adminOperator(v string) error {
	if !validAdminOperator(v) {
		return invalid("operator 须为 1..128 个有效字符")
	}
	return nil
}

// validAdminOperator mirrors the store bound: trimmed, valid UTF-8, 1..128 runes,
// no control characters. The BFF only ever forwards its verified username.
func validAdminOperator(v string) bool {
	if v == "" || strings.TrimSpace(v) != v {
		return false
	}
	n := 0
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return false
		}
		n++
	}
	return n >= 1 && n <= 128
}

// adminMissingResource is the visible contract state (§9.3) for a missing or
// non-actionable admin resource: 409/MALL_30008, never the order-domain 30001 and
// never a bare 500.
func adminMissingResource(msg string) error {
	return mallerr.ToGRPC(mallerr.E(mallerr.CodeFulfillmentInProgress, false, "%s", msg))
}

// adminStoreError maps store sentinels to the contract's visible states without
// ever echoing internal SQL text: an unconfigured Redis is 503, an undecidable
// recovery/lifecycle state or a missing resource is 409/30008, an unexpected
// SQL/connection failure is 503/50003, and a caller-context deadline keeps its
// own 504 mapping. Only a non-dependency internal error becomes 500.
func adminStoreError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrPromotionNotReady):
		return mallerr.ToGRPC(unavailable("管理活动 Redis 依赖未配置"))
	case errors.Is(err, store.ErrNotFound):
		return adminMissingResource("管理活动或任务不存在")
	case errors.Is(err, store.ErrPromotionRecoveryBlocked), errors.Is(err, store.ErrPromotionState),
		errors.Is(err, store.ErrPromotionRejected), errors.Is(err, store.ErrOutboxState),
		errors.Is(err, store.ErrManagedNotReady), errors.Is(err, store.ErrManagedPayloadConflict):
		return mallerr.ToGRPC(mallerr.E(mallerr.CodeFulfillmentInProgress, false, "管理活动状态不可执行，请检查恢复态后重试"))
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		// Preserve the caller-context mapping (504) rather than flattening it.
		return mallerr.ToGRPC(mallerr.E(mallerr.CodeUpstreamTimeout, false, "管理操作超时，请重试"))
	}
	// A genuine store error carrying a contract code keeps it; an unexpected
	// SQL/connection error is surfaced as an unavailable dependency, never 500
	// with raw SQL text.
	var me *mallerr.Error
	if errors.As(err, &me) {
		return mallerr.ToGRPC(err)
	}
	return mallerr.ToGRPC(unavailable("管理服务暂时不可用，请稍后重试"))
}

func (s *adminServer) ConfigurePromotion(ctx context.Context, in *mallv1.ConfigurePromotionReq) (*mallv1.PromotionReply, error) {
	if err := s.adminReady(ctx); err != nil {
		return nil, err
	}
	if in == nil {
		return nil, mallerr.ToGRPC(invalid("缺少配置参数"))
	}
	if err := adminID(in.GetGoodsId()); err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	if in.GetExpectedSaleModeVersion() > maxExactID {
		return nil, mallerr.ToGRPC(invalid("销售版本越界"))
	}
	if err := adminOperator(in.GetOperator()); err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	if in.GetStartAtMs() <= 0 || in.GetEndAtMs() <= in.GetStartAtMs() {
		return nil, mallerr.ToGRPC(invalid("活动时间窗非法"))
	}
	row, err := s.admin.ConfigurePromotion(ctx, in.GetGoodsId(), in.GetExpectedSaleModeVersion(), store.PromotionConfig{
		SeckillPriceCent: in.GetSeckillPriceCent(),
		Quantity:         in.GetQuantity(),
		StartAt:          time.UnixMilli(in.GetStartAtMs()),
		EndAt:            time.UnixMilli(in.GetEndAtMs()),
	}, in.GetOperator())
	if err != nil {
		return nil, adminStoreError(err)
	}
	view, err := s.admin.GetManagedPromotion(ctx, row.ID)
	if err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	if view == nil {
		return nil, mallerr.ToGRPC(internal("配置后活动视图缺失"))
	}
	return promotionReply(view), nil
}

func (s *adminServer) StopPromotion(ctx context.Context, in *mallv1.StopPromotionReq) (*mallv1.PromotionReply, error) {
	if err := s.adminReady(ctx); err != nil {
		return nil, err
	}
	if in == nil {
		return nil, mallerr.ToGRPC(invalid("缺少停止参数"))
	}
	if err := adminID(in.GetActivityId()); err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	if in.GetExpectedPromotionVersion() == 0 || in.GetExpectedPromotionVersion() > maxExactID {
		return nil, mallerr.ToGRPC(invalid("活动版本无效"))
	}
	if err := adminOperator(in.GetOperator()); err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	// The server clock decides the stop instant; no client now/stop_at is read.
	if err := s.admin.StopPromotion(ctx, in.GetActivityId(), in.GetExpectedPromotionVersion(), s.clock()); err != nil {
		return nil, adminStoreError(err)
	}
	view, err := s.admin.GetManagedPromotion(ctx, in.GetActivityId())
	if err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	if view == nil {
		return nil, adminMissingResource("管理活动不存在")
	}
	return promotionReply(view), nil
}

func (s *adminServer) ListPromotionActivities(ctx context.Context, in *mallv1.ListPromotionActivitiesReq) (*mallv1.ListPromotionActivitiesReply, error) {
	if err := s.adminReady(ctx); err != nil {
		return nil, err
	}
	if in == nil || in.GetLimit() < 1 || in.GetLimit() > 100 || in.GetAfter() > maxExactID {
		return nil, mallerr.ToGRPC(invalid("分页参数须 after≤2^53-1、limit 1..100"))
	}
	if in.GetGoodsId() > maxExactID {
		return nil, mallerr.ToGRPC(invalid("商品 ID 越界"))
	}
	rows, err := s.admin.ListManagedPromotions(ctx, in.GetAfter(), int(in.GetLimit()), in.GetGoodsId())
	if err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	items := make([]*mallv1.PromotionReply, 0, len(rows))
	for i := range rows {
		items = append(items, promotionReply(&rows[i]))
	}
	return &mallv1.ListPromotionActivitiesReply{Items: items}, nil
}

func (s *adminServer) ListFailedSeckillTasks(ctx context.Context, in *mallv1.ListFailedSeckillTasksReq) (*mallv1.ListFailedSeckillTasksReply, error) {
	if err := s.adminReady(ctx); err != nil {
		return nil, err
	}
	if in == nil || in.GetKind() != "managed_create" || in.GetLimit() < 1 || in.GetLimit() > 100 || in.GetAfter() > maxExactID {
		return nil, mallerr.ToGRPC(invalid("kind 仅支持 managed_create，limit 1..100"))
	}
	rows, err := s.admin.ListFailedManagedCreates(ctx, in.GetAfter(), int(in.GetLimit()))
	if err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	items := make([]*mallv1.FailedSeckillTask, 0, len(rows))
	for _, r := range rows {
		items = append(items, &mallv1.FailedSeckillTask{
			TaskId: r.TaskID, Kind: r.Kind, ActivityId: r.ActivityID, Voucher: r.Voucher,
			Generation: r.Generation, LastError: r.LastError, OriginalPayload: r.OriginalPayload,
		})
	}
	return &mallv1.ListFailedSeckillTasksReply{Items: items}, nil
}

func (s *adminServer) RequeueSeckillTask(ctx context.Context, in *mallv1.RequeueSeckillTaskReq) (*mallv1.SeckillTaskReply, error) {
	if err := s.adminReady(ctx); err != nil {
		return nil, err
	}
	if in == nil || in.GetKind() != "managed_create" {
		return nil, mallerr.ToGRPC(invalid("kind 仅支持 managed_create"))
	}
	if err := adminID(in.GetTaskId()); err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	if err := adminOperator(in.GetOperator()); err != nil {
		return nil, mallerr.ToGRPC(err)
	}
	if strings.TrimSpace(in.GetReason()) == "" || len([]rune(in.GetReason())) > 512 {
		return nil, mallerr.ToGRPC(invalid("reason 须为 1..512 个有效字符"))
	}
	if err := s.admin.RequeueManagedCreateKind(ctx, in.GetKind(), in.GetTaskId(), in.GetExpectedGeneration(), in.GetOperator(), in.GetReason()); err != nil {
		if errors.Is(err, store.ErrManagedKindUnsupported) {
			return nil, mallerr.ToGRPC(invalid("不支持的失败任务类型"))
		}
		return nil, adminStoreError(err)
	}
	return &mallv1.SeckillTaskReply{}, nil
}

func promotionReply(v *store.ManagedPromotionView) *mallv1.PromotionReply {
	return &mallv1.PromotionReply{
		ActivityId: v.ActivityID, GoodsId: v.GoodsID,
		OrdinaryPriceCent: v.OrdinaryPriceCent, SeckillPriceCent: v.SeckillPriceCent, Quantity: v.Quantity,
		StartAtMs: v.StartAtMs, EndAtMs: v.EndAtMs, EffectiveDeadlineMs: v.EffectiveDeadlineMs,
		StopAtMs: v.StopAtMs, PromotionVersion: v.PromotionVersion, SaleModeVersion: v.SaleModeVersion,
		PromotionState: v.StateName(), AllocationId: v.AllocationID, AllocationSource: v.AllocationSource,
	}
}
