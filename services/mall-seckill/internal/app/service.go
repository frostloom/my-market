package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/metrics"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/redis/go-redis/v9"
)

type ActivitySource interface {
	ListActivities(context.Context) ([]store.ActivityRow, error)
	GetActivity(context.Context, uint64) (*store.ActivityRow, error)
}
type TicketSource interface {
	GetTicket(context.Context, string) (*store.SeckillOrderRow, error)
}

// BuyerTicketSource is a read-side recovery capability; Buy never calls it.
type BuyerTicketSource interface {
	GetTicketByBuyer(context.Context, uint64, uint64) (*store.SeckillOrderRow, error)
}

// IntentSource reports whether the durable create-order outbox intent has been
// applied. It is the only proof that mall_orders exists, so a persisted ticket
// whose intent is still pending must keep reporting queued.
type IntentSource interface {
	CreateIntentDone(context.Context, string) (bool, error)
}

var _ ActivitySource = (*store.Store)(nil)
var _ TicketSource = (*store.Store)(nil)
var _ BuyerTicketSource = (*store.Store)(nil)
var _ IntentSource = (*store.Store)(nil)

// Service keeps Buy strictly Redis + producer only. Store and goods dependencies
// are read-side only; missing dependencies fail before reserving stock.
type Service struct {
	acts    ActivitySource
	tickets TicketSource
	intents IntentSource
	rdb     redis.Cmdable
	prod    seckill.Producer
	goods   GoodsSource
	now     func() time.Time
	// managedIngress is the explicit policy2 API entry switch. It defaults off;
	// the old constructor stays source-compatible and never opens the S path.
	managedIngress bool
}

func NewService(acts ActivitySource, tickets TicketSource, intents IntentSource, rdb redis.Cmdable, prod seckill.Producer, goods GoodsSource, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{acts: acts, tickets: tickets, intents: intents, rdb: rdb, prod: prod, goods: goods, now: now}
}

// SetManagedIngress is the explicit startup/test seam. Callers must run the
// deployment startup validator before passing true; it performs no I/O.
func (s *Service) SetManagedIngress(enabled bool) { s.managedIngress = enabled }

// ManagedIngressEnabled reports the explicit policy2 API entry switch.
func (s *Service) ManagedIngressEnabled() bool { return s != nil && s.managedIngress }

const maxExactID = 1<<53 - 1

func validID(id uint64) bool { return id > 0 && id <= maxExactID }
func missing(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return rv.IsNil()
	}
	return false
}
func unavailable(msg string) error {
	return mallerr.E(mallerr.CodeUpstreamUnavailable, true, "%s", msg)
}
func internal(msg string) error { return mallerr.E(mallerr.CodeInternal, true, "%s", msg) }
func invalid(msg string) error  { return mallerr.E(mallerr.CodeInvalidParam, false, "%s", msg) }
func voucherNotFound() error {
	return mallerr.E(mallerr.CodeVoucherNotFound, false, "抢购凭证不存在")
}

func (s *Service) Buy(ctx context.Context, activityID, tenantID uint64) (voucher string, resultErr error) {
	start := time.Now()
	defer func() {
		duration := time.Since(start)
		outcome := "ok"
		if resultErr != nil {
			outcome = "error"
			if status := mallerr.HTTPStatus(resultErr); status >= 400 && status < 500 {
				outcome = "rejected"
			}
		}
		metrics.ObserveSeckillStage("seckill", "buy_total", outcome, duration)
	}()
	if !validID(activityID) || !validID(tenantID) {
		return "", invalid("活动与租户 ID 无效")
	}
	if s == nil || missing(s.rdb) || missing(s.prod) {
		return "", unavailable("秒杀依赖不可用")
	}
	if s.managedIngress {
		return s.buyManaged(ctx, activityID, tenantID)
	}
	if selected, ok := s.prod.(interface{ TransportVersion() uint32 }); ok && selected.TransportVersion() != seckill.TransportKafka {
		return "", unavailable("RocketMQ ingress not ready: Task5/6/9 gates required")
	}
	now := s.now()
	prefix := "M" + now.Format("20060102150405")
	if now.IsZero() || len(prefix) != 15 {
		return "", internal("秒杀时钟无效")
	}
	reserveStart := time.Now()
	res, code, err := seckill.Reserve(ctx, s.rdb, activityID, tenantID, prefix, now)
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
	case seckill.ReserveExhausted, seckill.ReserveCorrupt:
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
	if err := publishErr; err != nil {
		result := unavailable("秒杀消息发布未确认，请查询凭证状态")
		if seckill.IsDefinitelyNotSent(err) {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_, releaseErr := seckill.Release(releaseCtx, s.rdb, activityID, tenantID, res.Voucher)
			cancel()
			// Checked refusals are operationally visible; never recreate stock or retry
			// compensation blindly. All ordinary publish errors retain the reservation.
			if releaseErr != nil {
				return "", errors.Join(result, fmt.Errorf("reservation release: %w", releaseErr))
			}
		}
		return "", result
	}
	return res.Voucher, nil
}

func (s *Service) ListActivities(ctx context.Context) ([]*mallv1.ActivityItem, error) {
	if s == nil || missing(s.acts) || missing(s.rdb) || missing(s.goods) {
		return nil, unavailable("秒杀列表依赖不可用")
	}
	rows, err := s.acts.ListActivities(ctx)
	if err != nil {
		return nil, unavailable("秒杀活动存储不可用")
	}
	now := s.now()
	if now.IsZero() {
		return nil, internal("秒杀时钟无效")
	}
	items := make([]*mallv1.ActivityItem, 0, len(rows))
	for _, row := range rows {
		if !validID(row.ID) || !validID(row.GoodsID) || row.TotalStock < 0 || row.SoldStock < 0 || row.SoldStock > row.TotalStock || row.PriceCent < 0 || !row.StartAt.Before(row.EndAt) {
			return nil, internal("秒杀活动状态损坏")
		}
		remain := int64(row.TotalStock - row.SoldStock)
		raw, err := s.rdb.Get(ctx, seckill.StockKey(row.ID)).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return nil, unavailable("秒杀库存查询失败")
		}
		if err == nil {
			remain, err = strconv.ParseInt(raw, 10, 32)
			if err != nil || remain < 0 || remain > int64(row.TotalStock) {
				return nil, internal("秒杀库存状态损坏")
			}
		}
		goodsCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		goods, err := s.goods.GetGoods(goodsCtx, &mallv1.GetGoodsReq{Id: row.GoodsID})
		cancel()
		if err != nil || goods == nil || goods.Id != row.GoodsID {
			return nil, unavailable("秒杀商品服务不可用")
		}
		status := "ongoing"
		if now.Before(row.StartAt) {
			status = "upcoming"
		} else if now.After(row.EndAt) {
			status = "ended"
		}
		items = append(items, &mallv1.ActivityItem{Id: row.ID, Goods: goods, SeckillPriceCent: row.PriceCent, Remain: int32(remain), StartAt: row.StartAt.Format(time.RFC3339), EndAt: row.EndAt.Format(time.RFC3339), Status: status})
	}
	return items, nil
}

// GetBuyerReservation recovers the caller's reservation by known activity and
// authenticated tenant, including after a lost/uncertain producer acknowledgement.
// The durable ticket wins; Redis reads are exact keys, never a global SCAN. A
// completed Redis miss is followed by another SQL read to cover commit+HDEL.
func (s *Service) GetBuyerReservation(ctx context.Context, activityID, tenantID uint64) (*mallv1.VoucherReply, error) {
	if !validID(activityID) || !validID(tenantID) {
		return nil, invalid("活动与租户 ID 无效")
	}
	if s == nil || missing(s.tickets) {
		return nil, unavailable("秒杀凭证存储不可用")
	}
	buyers, ok := s.tickets.(BuyerTicketSource)
	if !ok || missing(buyers) {
		return nil, unavailable("秒杀买家凭证查询不可用")
	}
	readTicket := func() (*mallv1.VoucherReply, error) {
		row, err := buyers.GetTicketByBuyer(ctx, activityID, tenantID)
		if err != nil {
			return nil, unavailable("秒杀买家凭证存储查询失败")
		}
		if row == nil {
			return nil, nil
		}
		if row.TenantID != tenantID {
			return nil, voucherNotFound()
		}
		if row.ActivityID != activityID || !validVoucher(row.VoucherNo) {
			return nil, internal("秒杀买家凭证存储状态损坏")
		}
		return s.persistedVoucher(ctx, row, row.VoucherNo, tenantID)
	}
	if reply, err := readTicket(); reply != nil || err != nil {
		return reply, err
	}
	if missing(s.rdb) {
		return nil, unavailable("秒杀待处理凭证查询不可用")
	}
	voucher, err := s.rdb.HGet(ctx, seckill.BuyerKey(activityID), strconv.FormatUint(tenantID, 10)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, unavailable("秒杀买家预留标记查询失败")
	}
	hasBuyer := err == nil
	if hasBuyer {
		if !validVoucher(voucher) {
			return nil, internal("秒杀买家预留标记损坏")
		}
		raw, err := s.rdb.HGet(ctx, seckill.PendingKey(activityID), voucher).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return nil, unavailable("秒杀待处理凭证读取失败")
		}
		if err == nil {
			ev, decodeErr := store.DecodeOrderEvent([]byte(raw))
			if decodeErr != nil || ev.Voucher != voucher || ev.ActivityID != activityID || ev.TenantID != tenantID {
				return nil, internal("秒杀待处理凭证数据损坏")
			}
			return &mallv1.VoucherReply{Voucher: voucher, Status: "queued"}, nil
		}
	}
	if reply, err := readTicket(); reply != nil || err != nil {
		return reply, err
	}
	if hasBuyer {
		return nil, unavailable("秒杀买家凭证交接尚未完成，请重试")
	}
	return nil, voucherNotFound()
}

func validVoucher(v string) bool {
	// A managed S voucher and a legacy M voucher are both valid public shapes;
	// any other 21-char string is rejected before SQL or Redis is touched.
	return seckill.ValidSeckillVoucher(v)
}
func (s *Service) GetVoucher(ctx context.Context, voucher string, tenantID uint64) (*mallv1.VoucherReply, error) {
	if !validVoucher(voucher) || !validID(tenantID) {
		return nil, invalid("凭证与租户 ID 无效")
	}
	if s == nil || missing(s.tickets) {
		return nil, unavailable("秒杀凭证存储不可用")
	}
	row, err := s.tickets.GetTicket(ctx, voucher)
	if err != nil {
		return nil, unavailable("秒杀凭证存储查询失败")
	}
	if row != nil {
		return s.persistedVoucher(ctx, row, voucher, tenantID)
	}
	if missing(s.rdb) {
		return nil, unavailable("秒杀待处理凭证查询不可用")
	}
	reply, err := s.pendingVoucher(ctx, voucher, tenantID)
	if reply != nil || err != nil {
		return reply, err
	}
	// A completed Redis miss may follow commit + HDEL after the first SQL
	// miss. Re-read SQL before returning 404; budget/backend failures above
	// remain unavailable rather than falling through to this handoff check.
	row, err = s.tickets.GetTicket(ctx, voucher)
	if err != nil {
		return nil, unavailable("秒杀凭证存储查询失败")
	}
	if row == nil {
		return nil, voucherNotFound()
	}
	return s.persistedVoucher(ctx, row, voucher, tenantID)
}

// persistedVoucher applies the exact tenant/voucher/status validation. A ticket
// in pending_payment is only payable once its durable create-order intent is
// done; until then mall_orders does not exist and the API keeps answering
// queued, so a conforming client cannot hit a payment 404. Statuses beyond
// pending_payment are already committed outcomes and never consult the intent.
func (s *Service) persistedVoucher(ctx context.Context, row *store.SeckillOrderRow, voucher string, tenantID uint64) (*mallv1.VoucherReply, error) {
	if row.TenantID != tenantID {
		return nil, voucherNotFound()
	}
	if row.VoucherNo != voucher {
		return nil, internal("秒杀凭证存储状态损坏")
	}
	statuses := map[int8]string{store.SeckillQueued: "queued", store.SeckillPendingPayment: "pending_payment", store.SeckillPaid: "paid", store.SeckillFulfilled: "fulfilled", store.SeckillTimeout: "timeout", store.SeckillCancelled: "cancelled"}
	status, ok := statuses[row.Status]
	if !ok {
		return nil, internal("秒杀凭证状态未知")
	}
	if row.Status == store.SeckillPendingPayment {
		if missing(s.intents) {
			return nil, unavailable("秒杀建单意图查询不可用")
		}
		done, err := s.intents.CreateIntentDone(ctx, voucher)
		if err != nil {
			return nil, unavailable("秒杀建单意图查询失败")
		}
		if !done {
			status = "queued"
		}
	}
	reply := &mallv1.VoucherReply{Voucher: voucher, Status: status}
	// SeckillOrderRow.ID is the eventual mall order ID; the order's public
	// business number is the voucher, not the numeric database ID. order_no is
	// advertised only once the order is durably payable.
	if row.Status != store.SeckillQueued && status != "queued" {
		reply.OrderNo = row.VoucherNo
	}
	return reply, nil
}

// There is no legacy voucher→activity index. This read-side-only fallback bounds
// both wall time and work. SCAN is not a snapshot and COUNT is a hint: exhausting
// the budget yields retryable unavailable, never a false not-found. Managed S
// vouchers use the exact per-prefix index and never enter this scan.
const pendingScanCalls = 100
const pendingScanKeys = 1000

func (s *Service) pendingVoucher(ctx context.Context, voucher string, tenantID uint64) (*mallv1.VoucherReply, error) {
	if seckill.ValidManagedVoucher(voucher) {
		// S vouchers resolve through the exact per-prefix index; no global SCAN.
		return s.managedPendingVoucher(ctx, voucher, tenantID)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	prefix := strings.TrimSuffix(seckill.PendingKey(0), "0")
	var cursor uint64
	seen := 0
	for calls := 0; calls < pendingScanCalls; calls++ {
		keys, next, err := s.rdb.Scan(ctx, cursor, prefix+"*", 100).Result()
		if err != nil {
			return nil, unavailable("秒杀待处理凭证扫描失败")
		}
		for _, key := range keys {
			seen++
			if seen > pendingScanKeys {
				return nil, unavailable("秒杀待处理凭证扫描超出预算")
			}
			id, err := strconv.ParseUint(strings.TrimPrefix(key, prefix), 10, 64)
			if err != nil || !validID(id) || key != seckill.PendingKey(id) {
				return nil, internal("秒杀待处理凭证命名空间损坏")
			}
			raw, err := s.rdb.HGet(ctx, key, voucher).Result()
			if errors.Is(err, redis.Nil) {
				continue
			}
			if err != nil {
				return nil, unavailable("秒杀待处理凭证读取失败")
			}
			var ev seckill.OrderEvent
			if err := json.Unmarshal([]byte(raw), &ev); err != nil || ev.Voucher != voucher || ev.ActivityID != id || !validID(ev.TenantID) || !validID(ev.GoodsID) {
				return nil, internal("秒杀待处理凭证数据损坏")
			}
			if ev.TenantID != tenantID {
				return nil, voucherNotFound()
			}
			return &mallv1.VoucherReply{Voucher: voucher, Status: "queued"}, nil
		}
		if next == 0 {
			// nil/nil denotes only a completed miss, not a tenant mismatch.
			// GetVoucher must re-read SQL to cover commit-before-pending-delete.
			return nil, nil
		}
		cursor = next
	}
	return nil, unavailable("秒杀待处理凭证扫描超出预算")
}
