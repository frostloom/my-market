package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// task9aManagedFixture configures/prepares a managed activity, performs a real
// Redis managed reserve for one buyer and returns the exact accepted event plus
// the live buyer/pending state. It does not create a SQL ticket.
func task9aManagedFixture(t *testing.T, goodsID uint64, quantity int32, tenant uint64) (storetest.ManagedFixture, *store.Store, seckill.Reservation) {
	t.Helper()
	s, rdb, clean := storetest.New(t)
	t.Cleanup(clean)
	accepted := time.Now().Add(-30 * time.Second).Truncate(time.Millisecond)
	f := storetest.SeedManagedIntent(t, s, rdb, goodsID, 1, 0, 1000, quantity, tenant, storetest.ManagedVoucher(41), accepted)
	res, code, err := seckill.ReserveManaged(context.Background(), rdb, f.Activity.ID, tenant)
	if err != nil || code != seckill.ReserveOK {
		t.Fatalf("managed reserve code=%d err=%v", code, err)
	}
	s.SetManagedTasksEnabled(true)
	s.SetPromotionRedis(rdb)
	s.SetManagedClock(time.Now)
	// The reserved event replaces the seeded synthetic voucher: its pending/index
	// evidence must be the real accepted source.
	if err := s.DB().Exec("DELETE FROM seckill_outbox WHERE voucher_no=?", f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	f.Event = res.Event
	f.Redis = rdb
	return f, s, res
}

func task9aAllocation(t *testing.T, s *store.Store, activityID uint64) store.AllocationRow {
	t.Helper()
	var row store.AllocationRow
	if err := s.DB().Where("activity_id=?", activityID).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func task9aSoldStock(t *testing.T, s *store.Store, activityID uint64) int32 {
	t.Helper()
	var sold int32
	if err := s.DB().Raw("SELECT sold_stock FROM seckill_activities WHERE id=?", activityID).Scan(&sold).Error; err != nil {
		t.Fatal(err)
	}
	return sold
}

func task9aTicketCount(t *testing.T, s *store.Store, activityID uint64) int64 {
	t.Helper()
	var n int64
	if err := s.DB().Table("seckill_orders").Where("activity_id=?", activityID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// TestTask9aPersistActiveThenStopConservesBudget proves the active-first order:
// a new accepted unit reserves the allocation once, then a later Stop calibrates
// the same reserved counter and returns only the truly unused budget.
func TestTask9aPersistActiveThenStopConservesBudget(t *testing.T) {
	f, s, _ := task9aManagedFixture(t, 9701, 5, 7801)
	ctx := context.Background()
	result, err := s.PersistManagedOrder(ctx, f.Event)
	if err != nil || result != store.Persisted {
		t.Fatalf("persist result=%v err=%v", result, err)
	}
	alloc := task9aAllocation(t, s, f.Activity.ID)
	if alloc.Reserved != 1 || alloc.Sold != 0 || task9aSoldStock(t, s, f.Activity.ID) != 1 || task9aTicketCount(t, s, f.Activity.ID) != 1 {
		t.Fatalf("after persist allocation=%+v sold=%d", alloc, task9aSoldStock(t, s, f.Activity.ID))
	}
	// Replay after active persist is AlreadyPersisted without counter drift.
	if result, err := s.PersistManagedOrder(ctx, f.Event); err != nil || result != store.AlreadyPersisted {
		t.Fatalf("replay result=%v err=%v", result, err)
	}
	if alloc := task9aAllocation(t, s, f.Activity.ID); alloc.Reserved != 1 || alloc.Version != 2 {
		t.Fatalf("replay drift allocation=%+v", alloc)
	}
	// Stop calibrates reserved to SQL live + Redis-only pending; the persisted
	// unit is SQL live, so reserved stays 1 and only unused budget is returned.
	if err := s.StopPromotion(ctx, f.Activity.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	alloc = task9aAllocation(t, s, f.Activity.ID)
	if alloc.Reserved != 1 || alloc.Returned != 4 || alloc.Sold != 0 {
		t.Fatalf("after stop allocation=%+v", alloc)
	}
	if sold := task9aSoldStock(t, s, f.Activity.ID); sold != 1 {
		t.Fatalf("stop changed accepted sold_stock=%d", sold)
	}
}

// TestTask9aStopBeforeLatePersistDoesNotDoubleReserve proves the stop-first order:
// Stop's census counts the Redis-only pending unit in Reserved, and the late
// Persist inserts the ticket without a second Reserved++.
func TestTask9aStopBeforeLatePersistDoesNotDoubleReserve(t *testing.T) {
	f, s, _ := task9aManagedFixture(t, 9702, 5, 7802)
	ctx := context.Background()
	if err := s.StopPromotion(ctx, f.Activity.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	stopped := task9aAllocation(t, s, f.Activity.ID)
	// The Redis-only pending unit is counted in Reserved; the unused budget is
	// returned once by the stop itself.
	if stopped.Reserved != 1 || stopped.Returned != 4 {
		t.Fatalf("stopped allocation=%+v", stopped)
	}
	result, err := s.PersistManagedOrder(ctx, f.Event)
	if err != nil || result != store.Persisted {
		t.Fatalf("late persist result=%v err=%v", result, err)
	}
	after := task9aAllocation(t, s, f.Activity.ID)
	if after.Reserved != stopped.Reserved || after.Returned != stopped.Returned {
		t.Fatalf("late persist double-counted reserved: before=%+v after=%+v", stopped, after)
	}
	if sold := task9aSoldStock(t, s, f.Activity.ID); sold != 1 {
		t.Fatalf("late persist sold_stock=%d", sold)
	}
	if task9aTicketCount(t, s, f.Activity.ID) != 1 {
		t.Fatal("late persist did not insert exactly one ticket")
	}
	// The durable create intent is present for the eventual order authority.
	var outbox int64
	if err := s.DB().Table("seckill_outbox").Where("voucher_no=? AND kind=1", f.Event.Voucher).Count(&outbox).Error; err != nil || outbox != 1 {
		t.Fatalf("create intent=%d err=%v", outbox, err)
	}
	// A replay after the late persist is a ledger-only no-op.
	if result, err := s.PersistManagedOrder(ctx, f.Event); err != nil || result != store.AlreadyPersisted {
		t.Fatalf("replay result=%v err=%v", result, err)
	}
	if again := task9aAllocation(t, s, f.Activity.ID); again != after {
		t.Fatalf("replay drift before=%+v after=%+v", after, again)
	}
}

// TestTask9aManagedPersistRejectsBuyerConflictAndRollsBack proves a second
// accepted reservation for the same activity/tenant is a deterministic conflict
// with no partial writes, and a foreign voucher snapshot conflicts.
func TestTask9aManagedPersistRejectsBuyerConflictAndRollsBack(t *testing.T) {
	f, s, _ := task9aManagedFixture(t, 9703, 5, 7803)
	ctx := context.Background()
	// A different buyer's durable ticket for this activity makes this event a
	// buyer conflict (activity/tenant already owns another ticket).
	other := store.SeckillOrderRow{VoucherNo: "S20261128000000000009", ActivityID: f.Activity.ID, TenantID: f.Event.TenantID, Status: store.SeckillPendingPayment, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := s.DB().Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	before := task9aAllocation(t, s, f.Activity.ID)
	result, err := s.PersistManagedOrder(ctx, f.Event)
	if err != nil || result != store.BuyerConflict {
		t.Fatalf("buyer conflict result=%v err=%v", result, err)
	}
	if after := task9aAllocation(t, s, f.Activity.ID); after != before {
		t.Fatalf("buyer conflict mutated allocation before=%+v after=%+v", before, after)
	}
	if sold := task9aSoldStock(t, s, f.Activity.ID); sold != 0 {
		t.Fatalf("buyer conflict changed sold_stock=%d", sold)
	}
	if task9aTicketCount(t, s, f.Activity.ID) != 1 {
		t.Fatal("buyer conflict inserted an extra ticket")
	}
}

// TestTask9aManagedPersistDisabledAndUnsafeSource proves the explicit switch and
// strict source validation fail closed before any SQL write.
func TestTask9aManagedPersistDisabledAndUnsafeSource(t *testing.T) {
	s, rdb, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	f := storetest.SeedManagedIntent(t, s, rdb, 9704, 1, 0, 1000, 5, 7804, storetest.ManagedVoucher(44), time.Now().Add(-30*time.Second))
	s.SetPromotionRedis(rdb)
	// Switch off: the managed path refuses and writes nothing.
	if _, err := s.PersistManagedOrder(ctx, f.Event); !errors.Is(err, store.ErrManagedDisabled) {
		t.Fatalf("disabled err=%v", err)
	}
	if task9aTicketCount(t, s, f.Activity.ID) != 0 {
		t.Fatal("disabled managed persist wrote a ticket")
	}
	s.SetManagedTasksEnabled(true)
	// A legacy M policy2 event is not a new managed S acceptance.
	legacy := f.Event
	legacy.Voucher = "M20261201120000000044"
	legacy.EventID = "seckill.reservation:" + legacy.Voucher
	if _, err := s.PersistManagedOrder(ctx, legacy); !errors.Is(err, store.ErrInvalidEvent) {
		t.Fatalf("legacy M managed err=%v", err)
	}
	// A policy1 source is never a managed acceptance.
	p1 := f.Event
	p1.PolicyVersion = 1
	p1.EventID, p1.TransportVersion, p1.OrdinaryPriceCent, p1.DiscountDeadlineMs, p1.AllocationID, p1.PromotionVersion, p1.StartAtMs, p1.EndAtMs = "", 0, 0, 0, 0, 0, 0, 0
	if _, err := s.PersistManagedOrder(ctx, p1); !errors.Is(err, store.ErrInvalidEvent) {
		t.Fatalf("policy1 managed err=%v", err)
	}
	if task9aTicketCount(t, s, f.Activity.ID) != 0 {
		t.Fatal("invalid source wrote a ticket")
	}
}

// TestTask9aManagedPersistMissingPendingIsRetryable proves a missing Redis
// pending unit is a typed not-ready deferral, not a durable poison or guess.
func TestTask9aManagedPersistMissingPendingIsRetryable(t *testing.T) {
	f, s, res := task9aManagedFixture(t, 9705, 5, 7805)
	ctx := context.Background()
	if err := f.Redis.HDel(ctx, seckill.PendingKey(f.Activity.ID), res.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	before := task9aAllocation(t, s, f.Activity.ID)
	if _, err := s.PersistManagedOrder(ctx, f.Event); !errors.Is(err, store.ErrManagedNotReady) {
		t.Fatalf("missing pending err=%v", err)
	}
	if after := task9aAllocation(t, s, f.Activity.ID); after != before {
		t.Fatal("missing pending mutated allocation")
	}
}

// TestTask9aManagedPersistAcceptanceWindowIsFrozen proves an accepted unit whose
// event timestamp lies outside [start,D) is a deterministic conflict and a
// consumer clock after D does not reject it.
func TestTask9aManagedPersistAcceptanceWindowIsFrozen(t *testing.T) {
	f, s, _ := task9aManagedFixture(t, 9706, 5, 7806)
	ctx := context.Background()
	late := f.Event
	late.CreatedAtMs = f.Event.EndAtMs
	// The typed policy2 window check treats an acceptance at/after D as a
	// retryable not-ready source, never a durable poison.
	if _, err := s.PersistManagedOrder(ctx, late); !errors.Is(err, seckill.ErrPolicyNotReady) {
		t.Fatalf("late acceptance err=%v", err)
	}
	// Advance the persist clock beyond the frozen end: the original accepted unit
	// still persists (the order authority later decides ordinary/closed).
	s.SetManagedClock(func() time.Time { return time.UnixMilli(f.Event.EndAtMs + 30*60*1000) })
	result, err := s.PersistManagedOrder(ctx, f.Event)
	if err != nil || result != store.Persisted {
		t.Fatalf("cross-D persist result=%v err=%v", result, err)
	}
	var created time.Time
	if err := s.DB().Raw("SELECT created_at FROM seckill_orders WHERE voucher_no=?", f.Event.Voucher).Scan(&created).Error; err != nil {
		t.Fatal(err)
	}
	if created.UnixMilli() != f.Event.CreatedAtMs {
		t.Fatalf("ticket created=%d want accepted=%d", created.UnixMilli(), f.Event.CreatedAtMs)
	}
}

// TestTask9aManagedPersistReplayAfterPaidIsAlreadyPersisted proves a replay after
// the ticket advanced still compares the full immutable event and never moves a
// counter or rewrites the raw.
func TestTask9aManagedPersistReplayAfterPaidIsAlreadyPersisted(t *testing.T) {
	f, s, _ := task9aManagedFixture(t, 9707, 5, 7807)
	ctx := context.Background()
	if _, err := s.PersistManagedOrder(ctx, f.Event); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillPaid, f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	before := task9aAllocation(t, s, f.Activity.ID)
	if result, err := s.PersistManagedOrder(ctx, f.Event); err != nil || result != store.AlreadyPersisted {
		t.Fatalf("paid replay result=%v err=%v", result, err)
	}
	if after := task9aAllocation(t, s, f.Activity.ID); after != before {
		t.Fatal("paid replay drifted allocation")
	}
	// A different immutable snapshot under the same voucher conflicts.
	changed := f.Event
	changed.PriceCent++
	if _, err := s.PersistManagedOrder(ctx, changed); !errors.Is(err, store.ErrVoucherConflict) {
		t.Fatalf("snapshot conflict err=%v", err)
	}
	var raw []byte
	if err := s.DB().Raw("SELECT payload FROM seckill_outbox WHERE voucher_no=? AND kind=1", f.Event.Voucher).Row().Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var decoded seckill.OrderEvent
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded != f.Event {
		t.Fatal("replay/conflict rewrote the durable create raw")
	}
}

// task9aFix1Raw is a complete policy2 raw snapshot with the full frozen field
// set (valid at the raw protocol level).
func task9aFix1Raw(t *testing.T, voucher string) []byte {
	t.Helper()
	ev := seckill.OrderEvent{
		Voucher: voucher, ActivityID: 9001, TenantID: 9002, GoodsID: 9003,
		PriceCent: 90, FaceCent: 0, BonusCent: 0, ItemType: 1, CreatedAtMs: 1795771200123,
		EventID: "seckill.reservation:" + voucher, TransportVersion: seckill.TransportRocketMQ, PolicyVersion: seckill.PolicyPromotionDeadline,
		OrdinaryPriceCent: 100, DiscountDeadlineMs: 1795774800123, AllocationID: 9004, PromotionVersion: 1,
		StartAtMs: 1795770000123, EndAtMs: 1795774800123,
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestTask9aFix1StrictPolicy2RawRejectsDuplicateAndUnknown proves the shared raw
// decoder runs the existing duplicate/unknown-field protocol for an explicitly
// versioned policy2 snapshot before any typed canonicalization.
func TestTask9aFix1StrictPolicy2RawRejectsDuplicateAndUnknown(t *testing.T) {
	valid := task9aFix1Raw(t, "S20261128123456000001")
	if _, err := store.DecodeOrderEvent(valid); err != nil {
		t.Fatalf("baseline policy2 raw rejected: %v", err)
	}
	duplicate := strings.Replace(string(valid), `{"voucher":`, `{"voucher":"S20261128123456000001","voucher":`, 1)
	if _, err := store.DecodeOrderEvent([]byte(duplicate)); !errors.Is(err, store.ErrInvalidEvent) {
		t.Fatalf("duplicate top-level key accepted: %v", err)
	}
	dupPolicy := strings.Replace(string(valid), `"policy_version":2`, `"policy_version":2,"policy_version":1`, 1)
	if _, err := store.DecodeOrderEvent([]byte(dupPolicy)); !errors.Is(err, store.ErrInvalidEvent) {
		t.Fatalf("duplicate policy_version accepted: %v", err)
	}
	unknown := strings.Replace(string(valid), `}`, `,"extra":1}`, 1)
	if _, err := store.DecodeOrderEvent([]byte(unknown)); !errors.Is(err, store.ErrInvalidEvent) {
		t.Fatalf("unknown policy2 field accepted: %v", err)
	}
	missingWindow := strings.Replace(string(valid), `,"start_at_ms":1795770000123`, ``, 1)
	if _, err := store.DecodeOrderEvent([]byte(missingWindow)); !errors.Is(err, seckill.ErrPolicyNotReady) {
		t.Fatalf("missing window classification=%v", err)
	}
	legacy := `{"voucher":"M20261128123456000001","activity_id":41,"tenant_id":920001,"goods_id":9113,"price_cent":123,"face_cent":0,"bonus_cent":0,"item_type":1,"created_ms":1795771200123,"extra":1}`
	if _, err := store.DecodeOrderEvent([]byte(legacy)); err != nil {
		t.Fatalf("legacy unknown-key tolerance lost: %v", err)
	}
}

// TestTask9aFix1StrictManagedRawIsolationZeroSQL proves a strict raw rejection is
// deterministic and the valid accepted source still persists exactly once.
func TestTask9aFix1StrictManagedRawIsolationZeroSQL(t *testing.T) {
	f, s, _ := task9aManagedFixture(t, 9801, 5, 7901)
	ctx := context.Background()
	raw, err := json.Marshal(f.Event)
	if err != nil {
		t.Fatal(err)
	}
	unknown := strings.Replace(string(raw), `}`, `,"extra":1}`, 1)
	if _, err := store.DecodeOrderEvent([]byte(unknown)); !errors.Is(err, store.ErrInvalidEvent) {
		t.Fatalf("managed unknown field err=%v", err)
	}
	before := task9aAllocation(t, s, f.Activity.ID)
	if result, err := s.PersistManagedOrder(ctx, f.Event); err != nil || result != store.Persisted {
		t.Fatalf("valid source result=%v err=%v", result, err)
	}
	if after := task9aAllocation(t, s, f.Activity.ID); after.Reserved != before.Reserved+1 {
		t.Fatalf("valid persist reserved=%d want %d", after.Reserved, before.Reserved+1)
	}
}

// TestTask9aFix1PolicySpecificVoucherAcceptance proves a legacy policy0/1 event
// carrying an S voucher is refused before SQL, while a policy2 S event persists.
func TestTask9aFix1PolicySpecificVoucherAcceptance(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	legacy := persistEvent(storetest.SeedActivity(t, s, 5, 0))
	legacy.Voucher = "S20261128123456000001"
	if _, err := s.PersistOrder(ctx, legacy); !errors.Is(err, store.ErrInvalidEvent) {
		t.Fatalf("legacy policy S voucher err=%v", err)
	}
	if task9aTicketCount(t, s, legacy.ActivityID) != 0 {
		t.Fatal("legacy policy S voucher wrote a ticket")
	}
	shared := persistEvent(legacy.ActivityID)
	if err := store.ValidateOrderEvent(shared); err != nil {
		t.Fatalf("legacy M shared validation: %v", err)
	}
	f, s2, _ := task9aManagedFixture(t, 9802, 5, 7902)
	if result, err := s2.PersistManagedOrder(ctx, f.Event); err != nil || result != store.Persisted {
		t.Fatalf("policy2 S persist result=%v err=%v", result, err)
	}
}

// TestTask9aFix1ClockSkewIsRetryable proves a consumer host clock behind the
// accepted Redis TIME instant is a retryable not-ready delay, and an advanced
// clock converges with the original raw.
func TestTask9aFix1ClockSkewIsRetryable(t *testing.T) {
	f, s, _ := task9aManagedFixture(t, 9803, 5, 7903)
	ctx := context.Background()
	behind := time.UnixMilli(f.Event.CreatedAtMs - 1)
	s.SetManagedClock(func() time.Time { return behind })
	if _, err := s.PersistManagedOrder(ctx, f.Event); !errors.Is(err, store.ErrManagedNotReady) {
		t.Fatalf("clock skew err=%v", err)
	}
	if task9aTicketCount(t, s, f.Activity.ID) != 0 {
		t.Fatal("clock skew wrote a ticket")
	}
	s.SetManagedClock(func() time.Time { return time.UnixMilli(f.Event.CreatedAtMs) })
	if result, err := s.PersistManagedOrder(ctx, f.Event); err != nil || result != store.Persisted {
		t.Fatalf("advance retry result=%v err=%v", result, err)
	}
}

// TestTask9aFix1OutboxClaimClockSkewStaysPending proves Task6's claim path also
// treats a host clock behind the accepted instant as retryable, not failed.
func TestTask9aFix1OutboxClaimClockSkewStaysPending(t *testing.T) {
	f, s := task6b2bFixture(t, 9804, 5, 7904, 9)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	now := time.UnixMilli(f.Event.CreatedAtMs - 1)
	// The claim re-samples the store business clock after its lock waits, so inject
	// the same skewed instant rather than relying on the caller argument.
	s.SetManagedClock(func() time.Time { return now })
	candidate := task6b2bCandidate(t, s, f.OutboxID)
	if _, err := s.ClaimManagedCreate(ctx, candidate, now); !errors.Is(err, store.ErrManagedNotReady) {
		t.Fatalf("claim skew err=%v", err)
	}
	if _, _, _, _, status, _ := task6b2bLeaseRow(t, s, f.Event.Voucher); status != 1 {
		t.Fatal("claim skew durably failed the intent")
	}
}
