package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
)

// task9aConsumerFixture performs a real managed Redis reserve for one buyer and
// enables the managed worker switch. It returns the accepted event plus store.
func task9aConsumerFixture(t *testing.T, goodsID uint64, quantity int32, tenant uint64) (*store.Store, *redis.Client, seckill.Reservation, storetest.ManagedFixture) {
	t.Helper()
	s, rdb, clean := storetest.New(t)
	t.Cleanup(clean)
	f := storetest.SeedManagedIntent(t, s, rdb, goodsID, 1, 0, 1000, quantity, tenant, storetest.ManagedVoucher(61), time.Now().Add(-30*time.Second))
	res, code, err := seckill.ReserveManaged(context.Background(), rdb, f.Activity.ID, tenant)
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("managed reserve code=%d err=%v", code, err)
	}
	if err := s.DB().Exec("DELETE FROM seckill_outbox WHERE voucher_no=?", f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	f.Event = res.Event
	f.Redis = rdb
	s.SetPromotionRedis(rdb)
	s.SetManagedTasksEnabled(true)
	s.SetManagedClock(time.Now)
	return s, rdb, res, f
}

// TestTask9aHandleEventRoutesPolicy2OnlyWhenEnabled proves the managed switch is
// the only thing that lifts the policy2 not-ready placeholder.
func TestTask9aHandleEventRoutesPolicy2OnlyWhenEnabled(t *testing.T) {
	s, rdb, res, _ := task9aConsumerFixture(t, 9751, 3, 7901)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	raw, err := json.Marshal(res.Event)
	if err != nil {
		t.Fatal(err)
	}
	// Off: policy2 stays a retryable not-ready placeholder, nothing persisted.
	s.SetManagedTasksEnabled(false)
	if err := h.HandleEvent(context.Background(), raw); !errors.Is(err, seckill.ErrPolicyNotReady) {
		t.Fatalf("disabled policy2 err=%v", err)
	}
	if ticket, err := s.GetTicket(context.Background(), res.Voucher); err != nil || ticket != nil {
		t.Fatalf("disabled policy2 persisted: %+v %v", ticket, err)
	}
	// On: the accepted source persists, the ticket exists and pending/index are
	// cleaned after commit.
	s.SetManagedTasksEnabled(true)
	if err := h.HandleEvent(context.Background(), raw); err != nil {
		t.Fatalf("enabled policy2 err=%v", err)
	}
	ticket, err := s.GetTicket(context.Background(), res.Voucher)
	if err != nil || ticket == nil || ticket.Status != store.SeckillPendingPayment {
		t.Fatalf("ticket=%+v err=%v", ticket, err)
	}
	if rdb.HExists(context.Background(), seckill.PendingKey(res.Event.ActivityID), res.Voucher).Val() {
		t.Fatal("managed pending not cleaned")
	}
	if rdb.HExists(context.Background(), seckill.VoucherIndexKey(res.Voucher[:15]), res.Voucher).Val() {
		t.Fatal("managed index field not cleaned")
	}
	// The buyer lifetime mark is deliberately retained.
	if got := rdb.HGet(context.Background(), seckill.BuyerKey(res.Event.ActivityID), "7901").Val(); got != res.Voucher {
		t.Fatalf("buyer mark=%q", got)
	}
	// Replay after the handoff is AlreadyPersisted and cannot double-count.
	if err := h.HandleEvent(context.Background(), raw); err != nil {
		t.Fatalf("replay err=%v", err)
	}
	if h.Stats().Persisted != 1 || h.Stats().AlreadyPersisted != 1 {
		t.Fatalf("stats=%+v", h.Stats())
	}
}

// TestTask9aCleanupCompareDeleteNeverErasesForeignMapping proves the post-commit
// cleanup refuses to remove an index field that maps another activity.
func TestTask9aCleanupCompareDeleteNeverErasesForeignMapping(t *testing.T) {
	s, rdb, res, _ := task9aConsumerFixture(t, 9752, 3, 7902)
	ctx := context.Background()
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	raw, err := json.Marshal(res.Event)
	if err != nil {
		t.Fatal(err)
	}
	indexKey := seckill.VoucherIndexKey(res.Voucher[:15])
	if err := rdb.HSet(ctx, indexKey, res.Voucher, "999999").Err(); err != nil {
		t.Fatal(err)
	}
	if err := h.HandleEvent(ctx, raw); err != nil {
		t.Fatalf("persist with foreign mapping err=%v", err)
	}
	// The ticket is durable; the cleanup error is observable but the foreign
	// mapping and the pending raw are not erased.
	if h.Stats().PendingCleanupErrors != 1 {
		t.Fatalf("cleanup error not surfaced: %+v", h.Stats())
	}
	if got := rdb.HGet(ctx, indexKey, res.Voucher).Val(); got != "999999" {
		t.Fatalf("foreign mapping erased: %q", got)
	}
	if !rdb.HExists(ctx, seckill.PendingKey(res.Event.ActivityID), res.Voucher).Val() {
		t.Fatal("pending erased against a foreign mapping")
	}
}

// TestTask9aManagedEventBuyerConflictIsIsolated proves a deterministic conflict
// is classified as an isolation (quarantine) outcome, not retried forever.
func TestTask9aManagedEventBuyerConflictIsIsolated(t *testing.T) {
	s, rdb, res, _ := task9aConsumerFixture(t, 9753, 3, 7903)
	ctx := context.Background()
	other := store.SeckillOrderRow{VoucherNo: "S20261128000000000019", ActivityID: res.Event.ActivityID, TenantID: res.Event.TenantID, Status: store.SeckillPendingPayment, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := s.DB().Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	raw, err := json.Marshal(res.Event)
	if err != nil {
		t.Fatal(err)
	}
	// HandleEvent returns the isolation error; the Kafka Handle adapter turns it
	// into a commit-after-audit. Either way it is a deterministic conflict, not a
	// retry loop.
	err = h.HandleEvent(ctx, raw)
	var isolated interface{ Error() string }
	if err == nil || !errors.As(err, &isolated) || !strings.HasPrefix(err.Error(), "buyer_conflict:") {
		t.Fatalf("buyer conflict not isolated: %v", err)
	}
	if h.Stats().Conflicts != 1 {
		t.Fatalf("stats=%+v", h.Stats())
	}
}

// TestTask9aFix1ManagedStrictRawQuarantinesWithoutSQL proves the consumer's raw
// boundary rejects a duplicate/unknown policy2 key as a deterministic poison
// before Persist, leaving no ticket/counter/outbox mutation.
func TestTask9aFix1ManagedStrictRawQuarantinesWithoutSQL(t *testing.T) {
	s, rdb, res, f := task9aConsumerFixture(t, 9754, 3, 7904)
	ctx := context.Background()
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	valid, err := json.Marshal(res.Event)
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"duplicate": strings.Replace(string(valid), `{"voucher":`, `{"voucher":"`+res.Voucher+`","voucher":`, 1),
		"unknown":   strings.Replace(string(valid), `}`, `,"extra":1}`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			err := h.HandleEvent(ctx, []byte(raw))
			var isolated interface{ Error() string }
			if err == nil || !errors.As(err, &isolated) || !strings.HasPrefix(err.Error(), "poison:") {
				t.Fatalf("strict raw not isolated: %v", err)
			}
		})
	}
	if ticket, err := s.GetTicket(ctx, res.Voucher); err != nil || ticket != nil {
		t.Fatalf("strict raw persisted: %+v %v", ticket, err)
	}
	var tickets, outbox int64
	if err := s.DB().Table("seckill_orders").Count(&tickets).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Table("seckill_outbox").Count(&outbox).Error; err != nil {
		t.Fatal(err)
	}
	if tickets != 0 || outbox != 0 {
		t.Fatalf("strict raw wrote SQL tickets=%d outbox=%d", tickets, outbox)
	}
	var sold int32
	if err := s.DB().Raw("SELECT sold_stock FROM seckill_activities WHERE id=?", f.Activity.ID).Scan(&sold).Error; err != nil || sold != 0 {
		t.Fatalf("strict raw moved sold_stock=%d err=%v", sold, err)
	}
	// The valid raw still persists on the managed path.
	validRaw, _ := json.Marshal(res.Event)
	if err := h.HandleEvent(ctx, validRaw); err != nil {
		t.Fatalf("valid raw err=%v", err)
	}
	if ticket, err := s.GetTicket(ctx, res.Voucher); err != nil || ticket == nil {
		t.Fatalf("valid raw not persisted: %+v %v", ticket, err)
	}
}
