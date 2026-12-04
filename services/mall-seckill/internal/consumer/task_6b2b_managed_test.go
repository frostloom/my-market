package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// TestTask6b2bManagedOutboxDisabledByDefault proves the managed worker path is a
// no-op unless the explicit deployment switch is on: no RPC, no row change.
func TestTask6b2bManagedOutboxDisabledByDefault(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	f := storetest.SeedManagedIntent(t, s, rdb, 9651, 1, 0, 1000, 5, 7701, storetest.ManagedVoucher(31), time.Now().Add(-30*time.Second))
	f.AcceptManagedTicket(t, s)
	calls := 0
	orders := &storetest.FakeOrderState{CreateFn: func(context.Context, *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
		calls++
		return &mallv1.OrderReply{OrderNo: f.Event.Voucher}, nil
	}}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	if err := h.ProcessManagedOutbox(context.Background(), orders, time.Now()); err != nil {
		t.Fatalf("disabled managed outbox err=%v", err)
	}
	if calls != 0 {
		t.Fatalf("disabled managed outbox called authority %d", calls)
	}
	if _, _, _, _, status, _ := task6b2bConsumerLease(t, s, f.Event.Voucher); status != 1 {
		t.Fatal("disabled managed outbox changed row state")
	}
}

// TestTask6b2bManagedOutboxClaimsCallsFinishes proves the enabled path claims the
// lease, sends the complete policy2 request from the frozen source and completes
// the intent.
func TestTask6b2bManagedOutboxClaimsCallsFinishes(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	f := storetest.SeedManagedIntent(t, s, rdb, 9652, 1, 0, 1000, 5, 7702, storetest.ManagedVoucher(32), time.Now().Add(-30*time.Second))
	f.AcceptManagedTicket(t, s)
	s.SetManagedTasksEnabled(true)
	var got *mallv1.CreateSeckillOrderReq
	orders := &storetest.FakeOrderState{CreateFn: func(_ context.Context, r *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
		got = r
		return &mallv1.OrderReply{
			OrderNo: r.GetVoucher(), Status: "created", AmountCent: r.GetPriceCent(),
			Quote: &mallv1.OrderQuote{Version: 1, Phase: "promotion", AmountCent: r.GetPriceCent(), DiscountDeadlineMs: r.GetEndAtMs(), PaymentDeadlineMs: r.GetEndAtMs() + 1800000},
		}, nil
	}}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	if err := h.ProcessManagedOutbox(context.Background(), orders, time.Now()); err != nil {
		t.Fatalf("managed outbox: %v", err)
	}
	if got == nil {
		t.Fatal("authority not called")
	}
	if got.GetPolicyVersion() != 2 || got.GetActivityId() != f.Event.ActivityID || got.GetAllocationId() != f.Event.AllocationID ||
		got.GetPromotionVersion() != f.Event.PromotionVersion || got.GetStartAtMs() != f.Event.StartAtMs || got.GetEndAtMs() != f.Event.EndAtMs ||
		got.GetAcceptedAtMs() != f.Event.CreatedAtMs || got.GetEventId() != f.Event.EventID || got.GetOrdinaryPriceCent() != f.Event.OrdinaryPriceCent {
		t.Fatalf("incomplete managed request: %+v", got)
	}
	gen, dep, owner, _, status, retry := task6b2bConsumerLease(t, s, f.Event.Voucher)
	if status != 2 || owner != "" || gen != 1 || dep != 1 || retry != 0 {
		t.Fatalf("managed completion gen=%d dep=%d owner=%q status=%d retry=%d", gen, dep, owner, status, retry)
	}
}

// TestTask6b2bManagedOutboxDependencyBackoff proves an authority dependency error
// leaves the intent pending with a separate attempt counter and no poison.
func TestTask6b2bManagedOutboxDependencyBackoff(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	f := storetest.SeedManagedIntent(t, s, rdb, 9653, 1, 0, 1000, 5, 7703, storetest.ManagedVoucher(33), time.Now().Add(-30*time.Second))
	f.AcceptManagedTicket(t, s)
	s.SetManagedTasksEnabled(true)
	orders := &storetest.FakeOrderState{CreateFn: func(context.Context, *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
		return nil, errors.New("authority unavailable")
	}}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	if err := h.ProcessManagedOutbox(context.Background(), orders, time.Now()); err != nil {
		t.Fatalf("dependency failure surfaced: %v", err)
	}
	_, dep, owner, _, status, retry := task6b2bConsumerLease(t, s, f.Event.Voucher)
	if status != 1 || owner != "" || dep != 1 || retry != 0 {
		t.Fatalf("dependency row status=%d owner=%q dep=%d retry=%d", status, owner, dep, retry)
	}
}

// TestTask6b2bManagedOutboxCorruptIsolated proves a corrupt payload is quarantined
// durably and reported, never retried as a legacy create.
func TestTask6b2bManagedOutboxCorruptIsolated(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	f := storetest.SeedManagedIntent(t, s, rdb, 9654, 1, 0, 1000, 5, 7704, storetest.ManagedVoucher(34), time.Now().Add(-30*time.Second))
	f.AcceptManagedTicket(t, s)
	s.SetManagedTasksEnabled(true)
	bad := f.Event
	bad.TenantID++
	raw, err := json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_outbox SET payload=? WHERE id=?", string(raw), f.OutboxID).Error; err != nil {
		t.Fatal(err)
	}
	calls := 0
	orders := &storetest.FakeOrderState{CreateFn: func(context.Context, *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
		calls++
		return nil, nil
	}}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	err = h.ProcessManagedOutbox(context.Background(), orders, time.Now())
	if !errors.Is(err, store.ErrManagedPayloadConflict) {
		t.Fatalf("corrupt managed intent err=%v", err)
	}
	if calls != 0 {
		t.Fatal("corrupt managed intent called authority")
	}
	if _, _, _, _, status, _ := task6b2bConsumerLease(t, s, f.Event.Voucher); status != 3 {
		t.Fatal("corrupt managed intent not durably failed")
	}
}

func task6b2bConsumerLease(t *testing.T, s *store.Store, voucher string) (generation, dependency uint64, owner string, until int64, status int8, retry int) {
	t.Helper()
	err := s.DB().Raw("SELECT generation,dependency_attempts,lease_owner,lease_until,status,retry_count FROM seckill_outbox WHERE voucher_no=? AND kind=1", voucher).
		Row().Scan(&generation, &dependency, &owner, &until, &status, &retry)
	if err != nil {
		t.Fatal(err)
	}
	return
}

// TestTask6b2bManagedFlagParsing covers the explicit off/on switch and its
// startup precondition (RocketMQ + Redis + complete layout).
func TestTask6b2bManagedFlagParsing(t *testing.T) {
	for value, want := range map[string]bool{"": false, "off": false, "on": true} {
		getenv := func(string) string { return value }
		got, err := seckill.ParseManagedTasks(getenv)
		if err != nil || got != want {
			t.Fatalf("ParseManagedTasks(%q)=%v,%v want %v", value, got, err, want)
		}
	}
	if _, err := seckill.ParseManagedTasks(func(string) string { return "maybe" }); err == nil {
		t.Fatal("invalid flag accepted")
	}
	if err := seckill.ValidateManagedTasksStartup(false, "kafka", false, errors.New("layout")); err != nil {
		t.Fatalf("disabled startup rejected: %v", err)
	}
	if err := seckill.ValidateManagedTasksStartup(true, "kafka", true, nil); err == nil {
		t.Fatal("managed on with kafka accepted")
	}
	if err := seckill.ValidateManagedTasksStartup(true, "rocketmq", false, nil); err == nil {
		t.Fatal("managed on without Redis accepted")
	}
	if err := seckill.ValidateManagedTasksStartup(true, "rocketmq", true, errors.New("partial lease layout")); err == nil {
		t.Fatal("managed on with partial layout accepted")
	}
	if err := seckill.ValidateManagedTasksStartup(true, "rocketmq", true, nil); err != nil {
		t.Fatalf("complete startup rejected: %v", err)
	}
}
