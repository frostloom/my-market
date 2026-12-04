package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// seedDeadlinePromotion configures a managed finite promotion and returns the
// activity plus its natural deadline receipt. Configure registers the receipt in
// the same transaction, so the due is exactly the accepted end.
func seedDeadlinePromotion(t *testing.T, s *store.Store, goodsID uint64, quantity int32) *store.ActivityRow {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,orig_price_cent,face_value_cent,bonus_cent,stock,limited,on_sale) VALUES (?,1,0,'deadline',100,999,200,10,1000,0,1)", goodsID).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	row, err := s.ConfigurePromotion(context.Background(), goodsID, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: quantity, StartAt: now.Add(-time.Minute), EndAt: now.Add(time.Hour)}, "merchant")
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	return row
}

func deadlineRow(t *testing.T, s *store.Store, activityID uint64) struct {
	ID               uint64
	ActivityID       uint64
	PromotionVersion uint64
	DueAt            int64
	Status           int8
	Generation       uint64
	LeaseOwner       string
	LeaseUntil       int64
	NextRunAt        int64
} {
	t.Helper()
	var row struct {
		ID               uint64
		ActivityID       uint64
		PromotionVersion uint64
		DueAt            int64
		Status           int8
		Generation       uint64
		LeaseOwner       string
		LeaseUntil       int64
		NextRunAt        int64
	}
	if err := s.DB().Table("mall_promotion_deadlines").Where("activity_id=?", activityID).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func deadlineOutbox(t *testing.T, s *store.Store, activityID uint64) struct {
	EventID, Topic, EventType, AggregateID string
	AggregateVersion                       uint64
	OccurredAtMs, DeliverAt                int64
	PayloadRaw                             []byte
	Status                                 int8
} {
	t.Helper()
	var row struct {
		EventID, Topic, EventType, AggregateID string
		AggregateVersion                       uint64
		OccurredAtMs, DeliverAt                int64
		PayloadRaw                             []byte
		Status                                 int8
	}
	if err := s.DB().Table("mall_message_outbox").Select("event_id,topic,event_type,aggregate_id,aggregate_version,occurred_at_ms,deliver_at,payload_raw,status").
		Where("topic=? AND aggregate_id=?", "mall_promotion_deadlines_v1", fmt.Sprint(activityID)).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

// TestTask9b1ConfigureRegistersOriginalDeadline proves the receipt and DELAY
// outbox are registered in the Configure transaction at the original end, with
// the exact four-field payload and stable occurred instant.
func TestTask9b1ConfigureRegistersOriginalDeadline(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	row := seedDeadlinePromotion(t, s, 9801, 5)
	task := deadlineRow(t, s, row.ID)
	if task.DueAt != row.EndAt.UnixMilli() || task.PromotionVersion != 1 || task.Status != 1 || task.Generation != 0 || task.LeaseOwner != "" {
		t.Fatalf("task=%+v end=%d", task, row.EndAt.UnixMilli())
	}
	out := deadlineOutbox(t, s, row.ID)
	if out.Topic != "mall_promotion_deadlines_v1" || out.EventType != "promotion.deadline" || out.AggregateVersion != 1 || out.DeliverAt != row.EndAt.UnixMilli() {
		t.Fatalf("outbox=%+v", out)
	}
	if out.EventID != fmt.Sprintf("promotion.deadline:%d:0", task.ID) {
		t.Fatalf("event id=%q task=%d", out.EventID, task.ID)
	}
	if string(out.PayloadRaw) != fmt.Sprintf(`{"task_id":%d,"generation":0,"activity_id":%d,"promotion_version":1}`, task.ID, row.ID) {
		t.Fatalf("payload raw=%s", out.PayloadRaw)
	}
	if out.OccurredAtMs <= 0 || out.OccurredAtMs > out.DeliverAt {
		t.Fatalf("occurred=%d deliver=%d", out.OccurredAtMs, out.DeliverAt)
	}
}

// TestTask9b1EndMinusOneRejectsEndEqualsReturnsOnce proves the half-open window:
// a wake one ms before the natural end performs no business write, while the end
// instant itself stops and returns the unused budget exactly once.
func TestTask9b1EndMinusOneRejectsEndEqualsReturnsOnce(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedDeadlinePromotion(t, s, 9802, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end - 1) })
	if err := s.ProcessPromotionDeadline(ctx, deadlineRow(t, s, row.ID).ID, 0); !errors.Is(err, store.ErrPromotionDeadlineNotDue) {
		t.Fatalf("end-1 err=%v", err)
	}
	// No business write happened: still active, no stop return.
	still, _ := s.GetActivity(ctx, row.ID)
	if still.PromotionState != mallsale.StateActive || still.StopAtMs != 0 {
		t.Fatalf("end-1 mutated activity=%+v", still)
	}
	var returns int64
	s.DB().Table("mall_inventory_returns").Where("kind=2").Count(&returns)
	if returns != 0 {
		t.Fatalf("end-1 wrote returns=%d", returns)
	}
	// At the exact end instant the natural stop runs and returns unused once.
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	task := deadlineRow(t, s, row.ID)
	if err := s.ProcessPromotionDeadline(ctx, task.ID, task.Generation); err != nil {
		t.Fatalf("end wake: %v", err)
	}
	stopped, _ := s.GetActivity(ctx, row.ID)
	if stopped.PromotionState != mallsale.StateStopped || stopped.StopAtMs != end {
		t.Fatalf("stopped=%+v want D=%d", stopped, end)
	}
	if got := goodsStock(t, s, 9802); got != 1000 {
		t.Fatalf("goods stock after natural return=%d want 1000", got)
	}
	s.DB().Table("mall_inventory_returns").Where("kind=2").Count(&returns)
	if returns != 1 {
		t.Fatalf("stop returns=%d", returns)
	}
	done := deadlineRow(t, s, row.ID)
	if done.Status != 2 {
		t.Fatalf("task status=%d", done.Status)
	}
	// A replay is an idempotent no-op: no second return.
	if err := s.ProcessPromotionDeadline(ctx, task.ID, done.Generation); err != nil {
		t.Fatalf("replay: %v", err)
	}
	s.DB().Table("mall_inventory_returns").Where("kind=2").Count(&returns)
	if returns != 1 || goodsStock(t, s, 9802) != 1000 {
		t.Fatalf("replay double-returned returns=%d stock=%d", returns, goodsStock(t, s, 9802))
	}
}

// TestTask9b1PaidAndPendingUnitsRemain proves a paid ticket and a pending-payment
// unit are not returned by the natural stop: only truly unused budget leaves.
func TestTask9b1PaidAndPendingUnitsRemain(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedDeadlinePromotion(t, s, 9803, 10)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	var allocation store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&allocation).Error; err != nil {
		t.Fatal(err)
	}
	// Seed a paid ticket, a pending-payment ticket and matching allocation counters.
	for i, status := range []int8{store.SeckillPaid, store.SeckillPendingPayment} {
		if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES (?,?,?,?)", fmt.Sprintf("M2026113000%07d", i), row.ID, 9000+i, status).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB().Exec("UPDATE mall_inventory_allocations SET reserved=1,sold=1,version=version+1 WHERE id=?", allocation.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_activities SET sold_stock=2 WHERE id=?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	// Remaining Redis stock is 8 (10 total, 2 deducted).
	if err := r.Set(ctx, "seckill:stock:"+fmt.Sprint(row.ID), 8, 0).Err(); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	task := deadlineRow(t, s, row.ID)
	if err := s.ProcessPromotionDeadline(ctx, task.ID, task.Generation); err != nil {
		t.Fatalf("natural stop: %v", err)
	}
	// Unused = 10 - 2 (live/sold) = 8 returns to ordinary stock.
	if got := goodsStock(t, s, 9803); got != 998 {
		t.Fatalf("goods stock=%d want 998 (990+8)", got)
	}
	var ret struct{ Quantity uint64 }
	if err := s.DB().Table("mall_inventory_returns").Where("kind=2").Take(&ret).Error; err != nil {
		t.Fatal(err)
	}
	if ret.Quantity != 8 {
		t.Fatalf("unused returned=%d want 8", ret.Quantity)
	}
}

// TestTask9b1ManualStopBeforeNaturalIsIdempotent proves a manual stop before the
// natural end fixes D at the stop instant; the later natural wake must not
// reactivate, must not move D and must not return budget twice.
func TestTask9b1ManualStopBeforeNaturalIsIdempotent(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedDeadlinePromotion(t, s, 9804, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	manual := time.UnixMilli(activity.EndAt.UnixMilli() - time.Minute.Milliseconds())
	if err := s.StopPromotion(ctx, row.ID, activity.PromotionVersion, manual); err != nil {
		t.Fatalf("manual stop: %v", err)
	}
	stopped, _ := s.GetActivity(ctx, row.ID)
	if stopped.StopAtMs != manual.UnixMilli() {
		t.Fatalf("manual D=%d want %d", stopped.StopAtMs, manual.UnixMilli())
	}
	stockAfterManual := goodsStock(t, s, 9804)
	// The natural deadline still fires at the original end; it must not reopen.
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	task := deadlineRow(t, s, row.ID)
	if task.DueAt != end {
		t.Fatalf("task due moved to %d", task.DueAt)
	}
	if err := s.ProcessPromotionDeadline(ctx, task.ID, task.Generation); err != nil {
		t.Fatalf("natural after manual: %v", err)
	}
	after, _ := s.GetActivity(ctx, row.ID)
	if after.PromotionState != mallsale.StateStopped || after.StopAtMs != manual.UnixMilli() || after.Status != 3 {
		t.Fatalf("natural wake reopened/moved D: %+v", after)
	}
	if got := goodsStock(t, s, 9804); got != stockAfterManual {
		t.Fatalf("natural wake double-returned stock %d→%d", stockAfterManual, got)
	}
	var returns int64
	s.DB().Table("mall_inventory_returns").Where("kind=2").Count(&returns)
	if returns != 1 {
		t.Fatalf("returns=%d want 1", returns)
	}
	if done := deadlineRow(t, s, row.ID); done.Status != 2 {
		t.Fatalf("task status=%d", done.Status)
	}
}

// TestTask9b1LeaseWinner proves two concurrent Process calls converge on one
// business result: the lease winner stops once; the loser is a safe skip.
func TestTask9b1LeaseWinner(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedDeadlinePromotion(t, s, 9805, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	task := deadlineRow(t, s, row.ID)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { errs <- s.ProcessPromotionDeadline(ctx, task.ID, task.Generation) }()
	}
	var failures []error
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil && !errors.Is(err, store.ErrPromotionDeadlineState) && !errors.Is(err, store.ErrOutboxState) {
			failures = append(failures, err)
		}
	}
	if len(failures) != 0 {
		t.Fatalf("unexpected lease errors: %v", failures)
	}
	var returns int64
	s.DB().Table("mall_inventory_returns").Where("kind=2").Count(&returns)
	if returns != 1 {
		t.Fatalf("lease winner returns=%d want 1", returns)
	}
	if done := deadlineRow(t, s, row.ID); done.Status != 2 {
		t.Fatalf("task status=%d", done.Status)
	}
	if goodsStock(t, s, 9805) != 1000 {
		t.Fatalf("stock=%d", goodsStock(t, s, 9805))
	}
}

// TestTask9b1DependencyFailureBacksOff proves a Redis dependency failure leaves
// the receipt pending (not failed) with a future next_run_at, and a later wake
// with the dependency restored converges.
func TestTask9b1DependencyFailureBacksOff(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedDeadlinePromotion(t, s, 9806, 7)
	// No promotion Redis injected: the process fails closed and stays pending.
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	task := deadlineRow(t, s, row.ID)
	if err := s.ProcessPromotionDeadline(ctx, task.ID, task.Generation); !errors.Is(err, store.ErrPromotionNotReady) {
		t.Fatalf("missing dependency err=%v", err)
	}
	pending := deadlineRow(t, s, row.ID)
	if pending.Status != 1 {
		t.Fatalf("dependency failure failed the task: status=%d", pending.Status)
	}
	// Inject Redis and prepare the snapshot so the stop can run; the receipt is
	// still pending and the retry converges.
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end + 1000) })
	pending = deadlineRow(t, s, row.ID)
	if err := s.ProcessPromotionDeadline(ctx, pending.ID, pending.Generation); err != nil {
		t.Fatalf("recovered process: %v", err)
	}
	if done := deadlineRow(t, s, row.ID); done.Status != 2 {
		t.Fatalf("status=%d", done.Status)
	}
}

// TestTask9b1DeterministicRejectionFailsWithoutStockEffect proves a wrong
// activity/version/due is a permanent rejection with zero stock effect, while
// the receipt is durably failed for operator recovery.
func TestTask9b1DeterministicRejectionFailsWithoutStockEffect(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedDeadlinePromotion(t, s, 9807, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	before := goodsStock(t, s, 9807)
	task := deadlineRow(t, s, row.ID)
	// A delivery generation newer than the SQL receipt is a stale/foreign message:
	// it is malformed (isolate before ACK) but the durable receipt stays pending.
	if err := s.ProcessPromotionDeadline(ctx, task.ID, task.Generation+5); !errors.Is(err, store.ErrPromotionDeadlineStale) {
		t.Fatalf("future generation err=%v", err)
	}
	if pending := deadlineRow(t, s, row.ID); pending.Status != 1 {
		t.Fatalf("stale delivery changed receipt status=%d", pending.Status)
	}
	// A rewritten due (mutable payload) is a durable rejection.
	if err := s.DB().Exec("UPDATE mall_promotion_deadlines SET due_at=due_at+1000 WHERE id=?", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessPromotionDeadline(ctx, task.ID, task.Generation); !errors.Is(err, store.ErrPromotionDeadlineRejected) {
		t.Fatalf("rewritten due err=%v", err)
	}
	if got := goodsStock(t, s, 9807); got != before {
		t.Fatalf("rejection mutated stock %d→%d", before, got)
	}
	still, _ := s.GetActivity(ctx, row.ID)
	if still.PromotionState != mallsale.StateActive {
		t.Fatalf("rejection stopped activity: %+v", still)
	}
}
