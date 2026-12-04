package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/app"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/redis/go-redis/v9"
)

// task9aManagedRedis prepares and activates a managed activity on a miniredis
// whose clock is real time, so the managed window contains now.
func task9aManagedRedis(t *testing.T, activity uint64, total int) (*redis.Client, seckill.ManagedPrepare) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	now := time.Now().UTC().Truncate(time.Millisecond)
	p := seckill.ManagedPrepare{
		ActivityID: activity, GoodsID: 9113, PriceCent: 90, ItemType: 1,
		StartAtMs: now.Add(-time.Minute).UnixMilli(), EndAtMs: now.Add(time.Hour).UnixMilli(),
		AllocationID: activity + 1000, AllocationSource: "finite_goods", Total: uint64(total),
		PromotionVersion: 1, OrdinaryPriceCent: 100, EffectiveDeadlineMs: now.Add(time.Hour).UnixMilli(),
	}
	if _, err := seckill.PrepareManaged(context.Background(), rdb, p); err != nil {
		t.Fatal(err)
	}
	if activated, err := seckill.ActivateManaged(context.Background(), rdb, activity, 1); err != nil || !activated {
		t.Fatalf("activate=%v err=%v", activated, err)
	}
	return rdb, p
}

// task9aTicketSource is a TicketSource whose GetTicket answers a scripted
// sequence, proving the SQL reread covers a completed Redis handoff.
type task9aTicketSource struct {
	rows []*store.SeckillOrderRow
	call int
	err  error
}

func (s *task9aTicketSource) CreateIntentDone(context.Context, string) (bool, error) {
	return false, nil
}

func (s *task9aTicketSource) GetTicket(context.Context, string) (*store.SeckillOrderRow, error) {
	s.call++
	if s.err != nil {
		return nil, s.err
	}
	if s.call > len(s.rows) {
		return nil, nil
	}
	return s.rows[s.call-1], nil
}

func TestTask9aBuyManagedReservesPublishesAndNeverReleases(t *testing.T) {
	rdb, p := task9aManagedRedis(t, 7811, 2)
	prod := &task3SelectedRocketProducer{}
	svc := app.NewService(nil, nil, nil, rdb, prod, nil, time.Now)
	svc.SetManagedIngress(true)
	voucher, err := svc.Buy(context.Background(), 7811, 920201)
	if err != nil {
		t.Fatalf("managed buy: %v", err)
	}
	if !seckill.ValidManagedVoucher(voucher) || prod.calls != 1 {
		t.Fatalf("voucher=%q publishes=%d", voucher, prod.calls)
	}
	var ev seckill.OrderEvent
	if err := json.Unmarshal(prod.body, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Voucher != voucher || ev.PolicyVersion != seckill.PolicyPromotionDeadline || ev.TransportVersion != seckill.TransportRocketMQ || ev.EndAtMs != p.EndAtMs {
		t.Fatalf("published event=%+v", ev)
	}
	// An uncertain publish keeps the S reservation (stock deducted, pending and
	// index retained); it never calls the legacy release/compensation path.
	prod.err = &seckill.DefinitelyNotSentError{Cause: errors.New("no route")}
	if _, err := svc.Buy(context.Background(), 7811, 920202); err == nil {
		t.Fatal("uncertain publish claimed success")
	} else {
		checkCode(t, err, mallerr.CodeUpstreamUnavailable)
	}
	if got := rdb.Get(context.Background(), seckill.StockKey(7811)).Val(); got != "0" {
		t.Fatalf("uncertain publish released stock: %q", got)
	}
	pending, err := rdb.HGet(context.Background(), seckill.PendingKey(7811), voucher).Result()
	if err != nil || pending == "" {
		t.Fatalf("uncertain publish lost pending: %v", err)
	}
	if mapped, found, err := seckill.ManagedVoucherActivity(context.Background(), rdb, voucher); err != nil || !found || mapped != 7811 {
		t.Fatalf("uncertain publish lost index: %d %v %v", mapped, found, err)
	}
}

func TestTask9aBuyManagedRequiresRocketMQAndExplicitSwitch(t *testing.T) {
	rdb, _ := task9aManagedRedis(t, 7812, 2)
	// Off: the legacy Kafka gate still rejects a RocketMQ producer before reserve.
	prod := &task3SelectedRocketProducer{}
	off := app.NewService(nil, nil, nil, rdb, prod, nil, time.Now)
	if _, err := off.Buy(context.Background(), 7812, 920210); err == nil {
		t.Fatal("managed activity bought while ingress off")
	}
	if got := rdb.Get(context.Background(), seckill.StockKey(7812)).Val(); got != "2" {
		t.Fatalf("off ingress mutated stock=%q", got)
	}
	// On with a Kafka transport is refused before reserve.
	on := app.NewService(nil, nil, nil, rdb, &fakeProducer{}, nil, time.Now)
	on.SetManagedIngress(true)
	if _, err := on.Buy(context.Background(), 7812, 920211); err == nil {
		t.Fatal("managed ingress accepted a Kafka producer")
	}
	if got := rdb.Get(context.Background(), seckill.StockKey(7812)).Val(); got != "2" {
		t.Fatalf("kafka transport mutated stock=%q", got)
	}
}

func TestTask9aGetVoucherUsesIndexAndRereadsSQL(t *testing.T) {
	rdb, _ := task9aManagedRedis(t, 7813, 2)
	prod := &task3SelectedRocketProducer{}
	svc := app.NewService(nil, nil, nil, rdb, prod, nil, time.Now)
	svc.SetManagedIngress(true)
	voucher, err := svc.Buy(context.Background(), 7813, 920220)
	if err != nil {
		t.Fatal(err)
	}
	// Pending S voucher resolves via the exact index without SQL.
	queued := app.NewService(nil, &task9aTicketSource{}, &task9aTicketSource{}, rdb, prod, nil, time.Now)
	reply, err := queued.GetVoucher(context.Background(), voucher, 920220)
	if err != nil || reply.GetStatus() != "queued" || reply.GetVoucher() != voucher {
		t.Fatalf("index query reply=%+v err=%v", reply, err)
	}
	// A different tenant sees not found, never the other buyer's voucher.
	if _, err := queued.GetVoucher(context.Background(), voucher, 920221); err == nil {
		t.Fatal("wrong tenant saw the voucher")
	} else {
		checkCode(t, err, mallerr.CodeVoucherNotFound)
	}
	// Completed handoff: pending deleted, index retained; the SQL reread returns
	// the committed ticket rather than a false 404.
	ctx := context.Background()
	if err := rdb.HDel(ctx, seckill.PendingKey(7813), voucher).Err(); err != nil {
		t.Fatal(err)
	}
	ticket := &store.SeckillOrderRow{VoucherNo: voucher, ActivityID: 7813, TenantID: 920220, Status: store.SeckillPaid, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	handoff := app.NewService(nil, &task9aTicketSource{rows: []*store.SeckillOrderRow{nil, ticket}}, nil, rdb, prod, nil, time.Now)
	reply, err = handoff.GetVoucher(ctx, voucher, 920220)
	if err != nil || reply.GetStatus() != "paid" || reply.GetOrderNo() != voucher {
		t.Fatalf("handoff reply=%+v err=%v", reply, err)
	}
	// Corrupt index type is an operational error, never a fake 404.
	if err := rdb.Set(ctx, seckill.VoucherIndexKey(voucher[:15]), "x", 0).Err(); err != nil {
		t.Fatal(err)
	}
	corrupt := app.NewService(nil, &task9aTicketSource{}, nil, rdb, prod, nil, time.Now)
	if _, err := corrupt.GetVoucher(ctx, voucher, 920220); err == nil {
		t.Fatal("corrupt index returned 404")
	} else {
		checkCode(t, err, mallerr.CodeInternal)
	}
}

func TestTask9aGetBuyerReservationStillUsesSQLAndActivityMark(t *testing.T) {
	// The buyer recovery path is unchanged: SQL first, then the exact activity
	// buyer mark. It must not require the per-prefix index.
	rdb, _ := task9aManagedRedis(t, 7814, 2)
	prod := &task3SelectedRocketProducer{}
	svc := app.NewService(nil, nil, nil, rdb, prod, nil, time.Now)
	svc.SetManagedIngress(true)
	voucher, err := svc.Buy(context.Background(), 7814, 920230)
	if err != nil {
		t.Fatal(err)
	}
	src := &task9aBuyerSource{}
	reader := app.NewService(nil, src, src, rdb, prod, nil, time.Now)
	reply, err := reader.GetBuyerReservation(context.Background(), 7814, 920230)
	if err != nil || reply.GetStatus() != "queued" || reply.GetVoucher() != voucher {
		t.Fatalf("buyer reservation reply=%+v err=%v", reply, err)
	}
	if _, err := reader.GetBuyerReservation(context.Background(), 7814, 920231); err == nil {
		t.Fatal("buyer recovery leaked another tenant")
	}
}

// task9aBuyerSource implements BuyerTicketSource/TicketSource/IntentSource with
// no rows, so GetBuyerReservation falls through to the activity buyer mark.
type task9aBuyerSource struct{}

func (task9aBuyerSource) GetTicket(context.Context, string) (*store.SeckillOrderRow, error) {
	return nil, nil
}
func (task9aBuyerSource) GetTicketByBuyer(context.Context, uint64, uint64) (*store.SeckillOrderRow, error) {
	return nil, nil
}
func (task9aBuyerSource) CreateIntentDone(context.Context, string) (bool, error) { return false, nil }

var _ = mallv1.BuyReq{}

// TestTask9aFix1GetVoucherMissingBuyerMarkIsRetryable proves a pending S voucher
// whose buyer mark cannot confirm ownership is a retryable 503, not a 500 or a
// false 404.
func TestTask9aFix1GetVoucherMissingBuyerMarkIsRetryable(t *testing.T) {
	rdb, _ := task9aManagedRedis(t, 7815, 2)
	prod := &task3SelectedRocketProducer{}
	svc := app.NewService(nil, nil, nil, rdb, prod, nil, time.Now)
	svc.SetManagedIngress(true)
	voucher, err := svc.Buy(context.Background(), 7815, 920240)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := rdb.HDel(ctx, seckill.BuyerKey(7815), "920240").Err(); err != nil {
		t.Fatal(err)
	}
	reader := app.NewService(nil, &task9aTicketSource{}, &task9aTicketSource{}, rdb, prod, nil, time.Now)
	if _, err := reader.GetVoucher(ctx, voucher, 920240); err == nil {
		t.Fatal("missing buyer mark returned success")
	} else {
		checkCode(t, err, mallerr.CodeUpstreamUnavailable)
	}
}
