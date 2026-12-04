package app

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/metrics"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/redis/go-redis/v9"
)

// buyManaged is the policy2 API entry. It requires an explicit RocketMQ
// producer; a Kafka or foreign transport is refused before any reservation.
// A failed/uncertain publish NEVER releases an S reservation: a Stop census may
// already have counted the Redis-only pending unit, and the original event is
// republished/queried instead. The response is retryable and queryable.
func (s *Service) buyManaged(ctx context.Context, activityID, tenantID uint64) (voucher string, resultErr error) {
	selected, ok := s.prod.(interface{ TransportVersion() uint32 })
	if !ok || selected.TransportVersion() != seckill.TransportRocketMQ {
		return "", unavailable("managed ingress requires the RocketMQ transport")
	}
	reserveStart := time.Now()
	res, code, err := seckill.ReserveManaged(ctx, s.rdb, activityID, tenantID)
	reserveDuration := time.Since(reserveStart)
	reserveOutcome := "error"
	if err == nil {
		switch code {
		case seckill.ReserveOK:
			reserveOutcome = "ok"
		case seckill.ReserveNotReady, seckill.ReserveNotOpen, seckill.ReserveSoldOut, seckill.ReserveDuplicate:
			reserveOutcome = "rejected"
		}
	}
	metrics.ObserveSeckillStage("seckill", "reserve", reserveOutcome, reserveDuration)
	if err != nil {
		if errors.Is(err, seckill.ErrCorruptState) {
			return "", internal("秒杀缓存状态损坏")
		}
		return "", unavailable("秒杀库存服务不可用")
	}
	switch code {
	case seckill.ReserveOK:
	case seckill.ReserveNotReady, seckill.ReserveNotOpen:
		return "", mallerr.E(mallerr.CodeSeckillNotOpen, false, "秒杀活动未开始或已结束")
	case seckill.ReserveSoldOut:
		return "", mallerr.E(mallerr.CodeSeckillSoldOut, false, "秒杀已抢完")
	case seckill.ReserveDuplicate:
		return "", mallerr.E(mallerr.CodeSeckillDuplicate, false, "不可重复抢购")
	case seckill.ReserveExhausted, seckill.ReserveCorrupt, seckill.ReserveClockUnsafe:
		return "", internal("秒杀凭证或缓存状态不可用")
	default:
		return "", internal("秒杀预留返回未知状态")
	}
	body, err := json.Marshal(res.Event)
	if err != nil {
		return "", internal("秒杀事件编码失败")
	}
	publishStart := time.Now()
	publishErr := s.prod.Publish(ctx, strconv.FormatUint(activityID, 10), body)
	publishDuration := time.Since(publishStart)
	publishOutcome := "ok"
	if publishErr != nil {
		publishOutcome = "error"
	}
	metrics.ObserveSeckillStage("seckill", "kafka_publish", publishOutcome, publishDuration)
	if publishErr != nil {
		// Never legacyRelease/compensate an S reservation here. The reservation
		// stays pending/indexed and republish converges the original event.
		return "", unavailable("秒杀消息发布未确认，请查询凭证状态")
	}
	return res.Voucher, nil
}

// managedPendingVoucher resolves an unpersisted S voucher through its exact
// per-prefix index (single HGET), then verifies the pending raw, buyer owner and
// tenant. It never scans the keyspace.
func (s *Service) managedPendingVoucher(ctx context.Context, voucher string, tenantID uint64) (*mallv1.VoucherReply, error) {
	activityID, found, err := seckill.ManagedVoucherActivity(ctx, s.rdb, voucher)
	if err != nil {
		if errors.Is(err, seckill.ErrCorruptState) {
			return nil, internal("秒杀凭证索引损坏")
		}
		return nil, unavailable("秒杀凭证索引查询失败")
	}
	if !found {
		// The index field is removed by the post-commit cleanup, so a miss can be a
		// completed handoff. Fall through to the caller's SQL reread; a true miss
		// there is a 404, never a false one.
		return nil, nil
	}
	raw, err := s.rdb.HGet(ctx, seckill.PendingKey(activityID), voucher).Result()
	if errors.Is(err, redis.Nil) {
		// The index outlived a completed handoff: the SQL reread covers commit.
		return nil, nil
	}
	if err != nil {
		return nil, unavailable("秒杀待处理凭证读取失败")
	}
	var ev seckill.OrderEvent
	if err := json.Unmarshal([]byte(raw), &ev); err != nil || ev.Voucher != voucher || ev.ActivityID != activityID || !validID(ev.TenantID) {
		return nil, internal("秒杀待处理凭证数据损坏")
	}
	if ev.TenantID != tenantID {
		return nil, voucherNotFound()
	}
	owner, err := s.rdb.HGet(ctx, seckill.BuyerKey(activityID), strconv.FormatUint(tenantID, 10)).Result()
	if errors.Is(err, redis.Nil) || (err == nil && owner != voucher) {
		// The pending unit exists but cannot be confirmed against the buyer mark.
		// It may be a handoff in progress; keep it retryable rather than 500.
		return nil, unavailable("秒杀预留交接尚未完成，请重试")
	}
	if err != nil {
		return nil, unavailable("秒杀买家预留标记查询失败")
	}
	return &mallv1.VoucherReply{Voucher: voucher, Status: "queued"}, nil
}
