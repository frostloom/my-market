package main

// Task 6b2a focused tests: managed quotation/payment deadline execution,
// bounded recovery backfill and safe operator requeue. Every fixture requires
// an explicitly owned random schema (never the deploy/compose fallback), so a
// plain `go test` without an owned DSN fails fast instead of touching live data.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/pkg/mallsale"
	"gorm.io/gorm"
)

// t6b2aStore is an owned managed store with the shared task tables emptied so a
// recovery pass only sees this test's rows.
func t6b2aStore(t *testing.T) *Store {
	t.Helper()
	s := ownedManagedStore(t)
	for _, table := range []string{"mall_message_outbox", "mall_deadline_tasks"} {
		if err := s.db.Exec("DELETE FROM " + table).Error; err != nil {
			t.Fatalf("clean %s: %v", table, err)
		}
	}
	return s
}

// t6b2aPromotionOrder creates one managed promotion order (quote v1 at the
// promotion price, D and D+30min deadlines).
func t6b2aPromotionOrder(t *testing.T, s *Store) (*Order, *managedFixture) {
	t.Helper()
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	return ord, f
}

func t6b2aQuoteRow(t *testing.T, s *Store, orderNo string, version uint64) quoteRow {
	t.Helper()
	var q quoteRow
	if err := s.db.Where("order_no=? AND quote_version=?", orderNo, version).Take(&q).Error; err != nil {
		t.Fatalf("quote %s v%d: %v", orderNo, version, err)
	}
	return q
}

// t6b2aSnapshotOutbox freezes the deadline outbox identity of one order so a
// recovery pass that must not rewrite raw/occurred/status is detectable.
func t6b2aSnapshotOutbox(t *testing.T, s *Store, orderNo string) []string {
	t.Helper()
	var rows []messageOutboxRow
	if err := s.db.Where("aggregate_id=? AND event_type='order.deadline'", orderNo).Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s|%s|%d|%d|%x", r.EventID, r.Topic, r.OccurredAtMs, r.Status, r.PayloadRaw))
	}
	return out
}

func t6b2aHasDeadline(s *Store, orderNo, taskType string, version uint64) bool {
	var n int64
	_ = s.db.Table("mall_deadline_tasks").Where("order_no=? AND task_type=? AND version=?", orderNo, taskType, version).Count(&n).Error
	return n > 0
}

// t6b2aAssertNoEffect pins a rejected managed deadline wake to zero business or
// receipt mutation.
func t6b2aAssertNoEffect(t *testing.T, s *Store, orderNo string, before deadlineRow) {
	t.Helper()
	if n := quoteRowCount(t, s, orderNo); n != 1 {
		t.Fatalf("rejected wake appended quote versions: %d", n)
	}
	if row := managedOrderOf(t, s, orderNo); row.Status != orderStatusCreated || row.CurrentQuoteVersion != 1 {
		t.Fatalf("rejected wake mutated order: %+v", row)
	}
	cur := deadlineByID(t, s, before.ID)
	if cur.Status != before.Status || cur.Generation != before.Generation || cur.AttemptCount != before.AttemptCount {
		t.Fatalf("rejected wake mutated receipt: %+v", cur)
	}
}

// ---------------------------------------------------------------------------
// Execution

func Test6b2aManagedDeadlineAtDRepricesAndFinishes(t *testing.T) {
	s := t6b2aStore(t)
	ord, f := t6b2aPromotionOrder(t, s)
	D := time.UnixMilli(f.deadline())
	qd := deadlineRowFor(t, s, ord.OrderNo, quoteTaskDeadline, 1)
	stockBefore := stockOf(t, s, f.goodsID)

	s.now = func() time.Time { return D }
	if err := s.ProcessDeadlineByID(context.Background(), qd.ID, qd.Generation); err != nil {
		t.Fatalf("managed D deadline: %v", err)
	}
	if q := quoteOf(t, s, ord.OrderNo, 2); q.Phase != quotePhaseOrdinary || q.AmountCent != f.ordinary {
		t.Fatalf("v2 quote=%+v", q)
	}
	if q := quoteOf(t, s, ord.OrderNo, 1); q.Phase != quotePhasePromotion || q.AmountCent != f.seckill {
		t.Fatalf("v1 history changed: %+v", q)
	}
	if row := managedOrderOf(t, s, ord.OrderNo); row.CurrentQuoteVersion != 2 || row.AmountCent != f.ordinary || row.Status != orderStatusCreated {
		t.Fatalf("order row=%+v", row)
	}
	// A fresh D+30min payment timeout for the new version is scheduled.
	pt2 := deadlineRowFor(t, s, ord.OrderNo, quoteTaskPaymentTimeout, 2)
	if pt2.Status != deadlinePending || pt2.DueAt != D.Add(30*time.Minute).UnixMilli() || pt2.Version != 2 {
		t.Fatalf("v2 payment timeout=%+v", pt2)
	}
	done := deadlineByID(t, s, qd.ID)
	if done.Status != deadlineDone || done.Generation != qd.Generation+1 || done.AttemptCount != 1 || done.LeaseOwner != "" || done.LeaseUntil != 0 {
		t.Fatalf("receipt=%+v", done)
	}
	if got := stockOf(t, s, f.goodsID); got != stockBefore {
		t.Fatalf("managed reprice wrote stock %d->%d", stockBefore, got)
	}
}

func Test6b2aManagedDeadlineAtDPlus30ClosesOnceNoStock(t *testing.T) {
	s := t6b2aStore(t)
	ord, f := t6b2aPromotionOrder(t, s)
	D := time.UnixMilli(f.deadline())
	qd := deadlineRowFor(t, s, ord.OrderNo, quoteTaskDeadline, 1)
	s.now = func() time.Time { return D }
	if err := s.ProcessDeadlineByID(context.Background(), qd.ID, qd.Generation); err != nil {
		t.Fatal(err)
	}
	pt2 := deadlineRowFor(t, s, ord.OrderNo, quoteTaskPaymentTimeout, 2)
	stockBefore := stockOf(t, s, f.goodsID)

	s.now = func() time.Time { return D.Add(30 * time.Minute) }
	if err := s.ProcessDeadlineByID(context.Background(), pt2.ID, pt2.Generation); err != nil {
		t.Fatalf("close at D+30: %v", err)
	}
	if row := orderByNo(t, s, ord.OrderNo); row.Status != orderStatusClosed || row.ClosedReason != closedReasonTimeout {
		t.Fatalf("order not closed: %+v", row)
	}
	if n := len(closedEventsOf(t, s, ord.OrderNo)); n != 1 {
		t.Fatalf("closed events=%d want 1", n)
	}
	if got := stockOf(t, s, f.goodsID); got != stockBefore {
		t.Fatalf("managed close restocked %d->%d", stockBefore, got)
	}
	// The stale v1 payment timeout is an idempotent skip: no second close/stock.
	pt1 := deadlineRowFor(t, s, ord.OrderNo, quoteTaskPaymentTimeout, 1)
	if err := s.ProcessDeadlineByID(context.Background(), pt1.ID, pt1.Generation); err != nil {
		t.Fatalf("stale wake: %v", err)
	}
	if n := len(closedEventsOf(t, s, ord.OrderNo)); n != 1 {
		t.Fatalf("stale wake closed again: %d", n)
	}
	if got := stockOf(t, s, f.goodsID); got != stockBefore {
		t.Fatalf("stale wake restocked %d->%d", stockBefore, got)
	}
}

func Test6b2aManagedDeadlineRejectionsRollbackZeroEffect(t *testing.T) {
	t.Run("before-due", func(t *testing.T) {
		s := t6b2aStore(t)
		ord, f := t6b2aPromotionOrder(t, s)
		qd := deadlineRowFor(t, s, ord.OrderNo, quoteTaskDeadline, 1)
		before := deadlineByID(t, s, qd.ID)
		D := time.UnixMilli(f.deadline())
		s.now = func() time.Time { return D.Add(-time.Millisecond) }
		err := s.ProcessDeadlineByID(context.Background(), qd.ID, qd.Generation)
		if !errors.Is(err, ErrTaskConflict) {
			t.Fatalf("before-due err=%v", err)
		}
		t6b2aAssertNoEffect(t, s, ord.OrderNo, before)
	})

	t.Run("future-generation", func(t *testing.T) {
		s := t6b2aStore(t)
		ord, f := t6b2aPromotionOrder(t, s)
		qd := deadlineRowFor(t, s, ord.OrderNo, quoteTaskDeadline, 1)
		before := deadlineByID(t, s, qd.ID)
		D := time.UnixMilli(f.deadline())
		// At D the core would reprice, but the future generation must roll it back.
		s.now = func() time.Time { return D }
		err := s.ProcessDeadlineByID(context.Background(), qd.ID, qd.Generation+1)
		if !errors.Is(err, ErrTaskConflict) {
			t.Fatalf("future-generation err=%v", err)
		}
		t6b2aAssertNoEffect(t, s, ord.OrderNo, before)
	})

	t.Run("future-quote-version", func(t *testing.T) {
		s := t6b2aStore(t)
		ord, f := t6b2aPromotionOrder(t, s)
		D := time.UnixMilli(f.deadline())
		future := deadlineRow{OrderNo: ord.OrderNo, TaskType: quoteTaskPaymentTimeout, Version: 99, DueAt: D.Add(30 * time.Minute).UnixMilli(),
			TaskReceipt: TaskReceipt{Status: deadlinePending, NextRunAt: D.Add(30 * time.Minute).UnixMilli(), CreatedAt: D.UnixMilli(), UpdatedAt: D.UnixMilli()}}
		if err := s.db.Create(&future).Error; err != nil {
			t.Fatal(err)
		}
		before := deadlineByID(t, s, future.ID)
		s.now = func() time.Time { return D.Add(30 * time.Minute) }
		err := s.ProcessDeadlineByID(context.Background(), future.ID, future.Generation)
		if !errors.Is(err, ErrQuoteFutureVersion) {
			t.Fatalf("future-version err=%v", err)
		}
		t6b2aAssertNoEffect(t, s, ord.OrderNo, before)
	})

	t.Run("aggregate-mismatch", func(t *testing.T) {
		s := t6b2aStore(t)
		ord, f := t6b2aPromotionOrder(t, s)
		qd := deadlineRowFor(t, s, ord.OrderNo, quoteTaskDeadline, 1)
		before := deadlineByID(t, s, qd.ID)
		D := time.UnixMilli(f.deadline())
		s.now = func() time.Time { return D }
		ctx := anchoredTaskContext(context.Background(), "M202601010000000000000")
		err := s.ProcessDeadlineByID(ctx, qd.ID, qd.Generation)
		if !errors.Is(err, errTaskAnchor) {
			t.Fatalf("aggregate-mismatch err=%v", err)
		}
		t6b2aAssertNoEffect(t, s, ord.OrderNo, before)
	})

	t.Run("wrong-due", func(t *testing.T) {
		s := t6b2aStore(t)
		ord, f := t6b2aPromotionOrder(t, s)
		D := time.UnixMilli(f.deadline())
		pt := deadlineRowFor(t, s, ord.OrderNo, quoteTaskPaymentTimeout, 1)
		if err := s.db.Model(&deadlineRow{}).Where("id=?", pt.ID).Update("due_at", D.Add(time.Hour).UnixMilli()).Error; err != nil {
			t.Fatal(err)
		}
		before := deadlineByID(t, s, pt.ID)
		// At D+30 the core would close; the history/due mismatch must roll back.
		s.now = func() time.Time { return D.Add(30 * time.Minute) }
		err := s.ProcessDeadlineByID(context.Background(), pt.ID, pt.Generation)
		if !errors.Is(err, ErrTaskConflict) {
			t.Fatalf("wrong-due err=%v", err)
		}
		t6b2aAssertNoEffect(t, s, ord.OrderNo, before)
	})
}

func Test6b2aManagedDeadlineIdempotentOldWakeAndTerminal(t *testing.T) {
	s := t6b2aStore(t)
	ctx := context.Background()
	ord, f := t6b2aPromotionOrder(t, s)
	D := time.UnixMilli(f.deadline())
	qd := deadlineRowFor(t, s, ord.OrderNo, quoteTaskDeadline, 1)
	s.now = func() time.Time { return D }
	if err := s.ProcessDeadlineByID(ctx, qd.ID, qd.Generation); err != nil {
		t.Fatal(err)
	}
	after := deadlineByID(t, s, qd.ID)
	// Old generation replay never overwrites the newer receipt or reprices again.
	if err := s.ProcessDeadlineByID(ctx, qd.ID, 0); err != nil {
		t.Fatalf("old-generation replay: %v", err)
	}
	if n := quoteRowCount(t, s, ord.OrderNo); n != 2 {
		t.Fatalf("old-generation replay appended versions: %d", n)
	}
	if cur := deadlineByID(t, s, qd.ID); cur.Generation != after.Generation || cur.Status != after.Status {
		t.Fatalf("old-generation replay overwrote receipt: %+v", cur)
	}

	// Paid terminal: a pending managed deadline is closed out with no business write.
	ord2, _ := t6b2aPromotionOrder(t, s)
	if err := s.db.Model(&orderRow{}).Where("order_no=?", ord2.OrderNo).Update("status", orderStatusPaid).Error; err != nil {
		t.Fatal(err)
	}
	qd2 := deadlineRowFor(t, s, ord2.OrderNo, quoteTaskDeadline, 1)
	s.now = func() time.Time { return D }
	if err := s.ProcessDeadlineByID(ctx, qd2.ID, qd2.Generation); err != nil {
		t.Fatalf("paid terminal: %v", err)
	}
	if row := orderByNo(t, s, ord2.OrderNo); row.Status != orderStatusPaid {
		t.Fatalf("paid terminal mutated order: %+v", row)
	}
	if n := quoteRowCount(t, s, ord2.OrderNo); n != 1 {
		t.Fatalf("paid terminal wrote quote: %d", n)
	}
	if done := deadlineByID(t, s, qd2.ID); done.Status != deadlineDone {
		t.Fatalf("paid terminal receipt=%+v", done)
	}
}

func Test6b2aManagedDeadlineState4RetryNotPoison(t *testing.T) {
	s := t6b2aStore(t)
	ord, f := t6b2aPromotionOrder(t, s)
	qd := deadlineRowFor(t, s, ord.OrderNo, quoteTaskDeadline, 1)
	D := time.UnixMilli(f.deadline())
	s.now = func() time.Time { return D }
	if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=? WHERE id=?", mallsale.StateRecoveryBlocked, f.activityID).Error; err != nil {
		t.Fatal(err)
	}
	err := s.ProcessDeadlineByID(context.Background(), qd.ID, qd.Generation)
	if !errors.Is(err, ErrTaskNotReady) {
		t.Fatalf("state4 err=%v want ErrTaskNotReady", err)
	}
	if cur := deadlineByID(t, s, qd.ID); cur.Status != deadlinePending {
		t.Fatalf("state4 poisoned the deadline: %+v", cur)
	}
	if n := quoteRowCount(t, s, ord.OrderNo); n != 1 {
		t.Fatalf("state4 wrote quote: %d", n)
	}
}

func Test6b2aManagedDeadlineLeaseFencing(t *testing.T) {
	s := t6b2aStore(t)
	ord, f := t6b2aPromotionOrder(t, s)
	qd := deadlineRowFor(t, s, ord.OrderNo, quoteTaskDeadline, 1)
	D := time.UnixMilli(f.deadline())
	s.now = func() time.Time { return D }
	// A live foreign lease blocks the claim and rolls back the core reprice.
	if err := s.db.Exec("UPDATE mall_deadline_tasks SET lease_owner='other', lease_until=? WHERE id=?", D.Add(10*time.Second).UnixMilli(), qd.ID).Error; err != nil {
		t.Fatal(err)
	}
	err := s.ProcessDeadlineByID(context.Background(), qd.ID, qd.Generation)
	if !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("leased err=%v", err)
	}
	if n := quoteRowCount(t, s, ord.OrderNo); n != 1 {
		t.Fatalf("leased call wrote quote: %d", n)
	}
	// An expired lease is claimable.
	if err := s.db.Exec("UPDATE mall_deadline_tasks SET lease_owner='', lease_until=0 WHERE id=?", qd.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessDeadlineByID(context.Background(), qd.ID, qd.Generation); err != nil {
		t.Fatalf("expired lease: %v", err)
	}
	if n := quoteRowCount(t, s, ord.OrderNo); n != 2 {
		t.Fatalf("expired lease did not reprice: %d", n)
	}
}

// ---------------------------------------------------------------------------
// Recovery backfill

func Test6b2aManagedRecoveryBackfillsMissingDeadlines(t *testing.T) {
	s := t6b2aStore(t)
	ord, f := t6b2aPromotionOrder(t, s)
	D := time.UnixMilli(f.deadline())
	q := t6b2aQuoteRow(t, s, ord.OrderNo, 1)
	// Simulate a quote whose deadline rows/outbox never committed.
	for _, stmt := range []string{"DELETE FROM mall_deadline_tasks WHERE order_no=?", "DELETE FROM mall_message_outbox WHERE aggregate_id=?"} {
		if err := s.db.Exec(stmt, ord.OrderNo).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := D.Add(-time.Minute)
	s.now = func() time.Time { return now }
	if err := s.RunDueOrderTasks(context.Background(), now, 10); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	qd := deadlineRowFor(t, s, ord.OrderNo, quoteTaskDeadline, 1)
	pt := deadlineRowFor(t, s, ord.OrderNo, quoteTaskPaymentTimeout, 1)
	for _, d := range []deadlineRow{qd, pt} {
		var out messageOutboxRow
		eventID := fmt.Sprintf("order.deadline:%d:%d", d.ID, d.Generation)
		if err := s.db.Where("event_id=?", eventID).Take(&out).Error; err != nil {
			t.Fatalf("backfilled message %s: %v", eventID, err)
		}
		if out.OccurredAtMs != q.CreatedAtMS {
			t.Fatalf("occurred=%d want historical quote creation %d", out.OccurredAtMs, q.CreatedAtMS)
		}
	}
	before := t6b2aSnapshotOutbox(t, s, ord.OrderNo)
	// A second pass is idempotent: no raw/occurred/status rewrite.
	if err := s.RunDueOrderTasks(context.Background(), now, 10); err != nil {
		t.Fatalf("recovery replay: %v", err)
	}
	if after := t6b2aSnapshotOutbox(t, s, ord.OrderNo); !reflect.DeepEqual(before, after) {
		t.Fatalf("recovery rewrote outbox:\nbefore=%v\nafter=%v", before, after)
	}
	// A delivered message keeps its status and bytes.
	var ptOut messageOutboxRow
	ptEvent := fmt.Sprintf("order.deadline:%d:%d", pt.ID, pt.Generation)
	if err := s.db.Where("event_id=?", ptEvent).Take(&ptOut).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&messageOutboxRow{}).Where("id=?", ptOut.ID).Update("status", messageDelivered).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RunDueOrderTasks(context.Background(), now, 10); err != nil {
		t.Fatalf("recovery after delivery: %v", err)
	}
	var kept messageOutboxRow
	if err := s.db.Where("id=?", ptOut.ID).Take(&kept).Error; err != nil {
		t.Fatal(err)
	}
	if kept.Status != messageDelivered || kept.OccurredAtMs != q.CreatedAtMS || string(kept.PayloadRaw) != string(ptOut.PayloadRaw) {
		t.Fatalf("recovery overwrote a delivered message: %+v", kept)
	}
}

func Test6b2aManagedRecoveryNeverRequeuesFailed(t *testing.T) {
	s := t6b2aStore(t)
	ord, f := t6b2aPromotionOrder(t, s)
	D := time.UnixMilli(f.deadline())
	pt := deadlineRowFor(t, s, ord.OrderNo, quoteTaskPaymentTimeout, 1)
	if err := s.db.Model(&deadlineRow{}).Where("id=?", pt.ID).Updates(map[string]any{"status": deadlineFailed, "last_error": "poison"}).Error; err != nil {
		t.Fatal(err)
	}
	before := t6b2aSnapshotOutbox(t, s, ord.OrderNo)
	now := D.Add(-time.Minute)
	s.now = func() time.Time { return now }
	if err := s.RunDueOrderTasks(context.Background(), now, 10); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if cur := deadlineByID(t, s, pt.ID); cur.Status != deadlineFailed {
		t.Fatalf("failed deadline auto-requeued: %+v", cur)
	}
	if after := t6b2aSnapshotOutbox(t, s, ord.OrderNo); !reflect.DeepEqual(before, after) {
		t.Fatalf("failed deadline republished:\nbefore=%v\nafter=%v", before, after)
	}
}

func Test6b2aManagedRecoveryLowBadIDDoesNotStarve(t *testing.T) {
	s := t6b2aStore(t)
	bad, _ := t6b2aPromotionOrder(t, s)
	good, gf := t6b2aPromotionOrder(t, s)
	// Corrupt the lower-ID order (origin survives, current version zero) and make
	// the higher-ID order's deadlines/outbox missing.
	if err := s.db.Exec("UPDATE mall_orders SET current_quote_version=0 WHERE order_no=?", bad.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"DELETE FROM mall_deadline_tasks WHERE order_no=?", "DELETE FROM mall_message_outbox WHERE aggregate_id=?"} {
		if err := s.db.Exec(stmt, good.OrderNo).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.UnixMilli(gf.deadline()).Add(-time.Minute)
	s.now = func() time.Time { return now }
	// limit=1 walks one candidate per pass; the low bad ID must not strand the
	// higher good ID across passes.
	for i := 0; i < 3; i++ {
		_ = s.RunDueOrderTasks(context.Background(), now, 1)
	}
	if !t6b2aHasDeadline(s, good.OrderNo, quoteTaskPaymentTimeout, 1) {
		t.Fatal("higher-ID good order was starved by the low bad ID")
	}
}

// ---------------------------------------------------------------------------
// Safe requeue

func Test6b2aRequeueManagedDeadlineSafeAndUnsafe(t *testing.T) {
	s := t6b2aStore(t)
	ctx := context.Background()
	ord, f := t6b2aPromotionOrder(t, s)
	_ = f
	pt := deadlineRowFor(t, s, ord.OrderNo, quoteTaskPaymentTimeout, 1)
	if err := s.db.Model(&deadlineRow{}).Where("id=?", pt.ID).Updates(map[string]any{"status": deadlineFailed, "last_error": "poison"}).Error; err != nil {
		t.Fatal(err)
	}
	before := deadlineByID(t, s, pt.ID)
	// Stale generation on a failed row is unsafe.
	if err := s.RequeueDeadlineTask(ctx, pt.ID, before.Generation+1, "ops", "stale"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("stale requeue err=%v", err)
	}
	// The correct generation requeues pending with preserved due/version/raw.
	if err := s.RequeueDeadlineTask(ctx, pt.ID, before.Generation, "ops", "retry managed"); err != nil {
		t.Fatalf("managed requeue: %v", err)
	}
	row := deadlineByID(t, s, pt.ID)
	if row.Status != deadlinePending || row.Generation != before.Generation+1 || row.DueAt != before.DueAt ||
		row.Version != before.Version || row.NextRunAt != before.DueAt || row.LeaseOwner != "" || row.LeaseUntil != 0 {
		t.Fatalf("managed requeue row=%+v", row)
	}
	var audit taskAuditRow
	if err := s.db.Where("source='deadline' AND message_id=?", uitoa(pt.ID)).Order("id DESC").First(&audit).Error; err != nil {
		t.Fatal(err)
	}
	if audit.FromGeneration != before.Generation || audit.ToGeneration != before.Generation+1 || audit.Operator != "ops" {
		t.Fatalf("managed requeue audit=%+v", audit)
	}
	// A done deadline is not revivable.
	if err := s.db.Model(&deadlineRow{}).Where("id=?", pt.ID).Update("status", deadlineDone).Error; err != nil {
		t.Fatal(err)
	}
	cur := deadlineByID(t, s, pt.ID)
	if err := s.RequeueDeadlineTask(ctx, pt.ID, cur.Generation, "ops", "done"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("done requeue err=%v", err)
	}
	// A terminal order is not revivable.
	if err := s.db.Model(&deadlineRow{}).Where("id=?", pt.ID).Update("status", deadlineFailed).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&orderRow{}).Where("order_no=?", ord.OrderNo).Update("status", orderStatusClosed).Error; err != nil {
		t.Fatal(err)
	}
	cur = deadlineByID(t, s, pt.ID)
	if err := s.RequeueDeadlineTask(ctx, pt.ID, cur.Generation, "ops", "closed"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("terminal requeue err=%v", err)
	}
}

func Test6b2aRequeueManagedEnvelopeAnchors(t *testing.T) {
	s := t6b2aStore(t)
	ctx := context.Background()
	ord, f := t6b2aPromotionOrder(t, s)
	_ = f
	pt := deadlineRowFor(t, s, ord.OrderNo, quoteTaskPaymentTimeout, 1)
	var original messageOutboxRow
	eventID := fmt.Sprintf("order.deadline:%d:%d", pt.ID, pt.Generation)
	if err := s.db.Where("event_id=?", eventID).Take(&original).Error; err != nil {
		t.Fatalf("original deadline outbox: %v", err)
	}
	body, err := json.Marshal(original.envelope())
	if err != nil {
		t.Fatal(err)
	}
	// Drop the original DELAY outbox row so this exercises a past-due managed
	// deadline that now only exists on the NORMAL work channel (as the relay does).
	if err := s.db.Exec("DELETE FROM mall_message_outbox WHERE event_id=?", eventID).Error; err != nil {
		t.Fatal(err)
	}
	// A past-due managed deadline on the NORMAL work channel is a known policy.
	id := isolatedRaw(t, s, "mall_order_work_v1", eventID, body)
	if err := s.RequeueFailedMessage(ctx, id, 0, "ops", "managed deadline"); err != nil {
		t.Fatalf("requeue managed failed message: %v", err)
	}
	var out messageOutboxRow
	if err := s.db.Where("event_id=?", eventID).Take(&out).Error; err != nil {
		t.Fatalf("re-emitted: %v", err)
	}
	if out.EventType != "order.deadline" || out.DeliverAt != 0 {
		t.Fatalf("re-emitted outbox=%+v", out)
	}
	// A payload task_type that does not match the referenced deadline is unsafe.
	badEnv := original.envelope()
	badEnv.Payload = json.RawMessage(fmt.Sprintf(`{"task_id":%d,"generation":%d,"task_type":%q,"version":1}`, pt.ID, pt.Generation, quoteTaskDeadline))
	badBody, _ := json.Marshal(badEnv)
	badID := isolatedRaw(t, s, "mall_order_work_v1", "bad-broker-id", badBody)
	if err := s.RequeueFailedMessage(ctx, badID, 0, "ops", "bad anchor"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("bad managed anchor err=%v", err)
	}
	// A failed managed outbox row is republished pending with the same event id.
	if err := s.db.Model(&messageOutboxRow{}).Where("id=?", out.ID).Update("status", messageFailed).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueMessageOutbox(ctx, out.ID, out.Generation, "ops", "retry managed outbox"); err != nil {
		t.Fatalf("requeue managed outbox: %v", err)
	}
	var re messageOutboxRow
	if err := s.db.Where("id=?", out.ID).Take(&re).Error; err != nil {
		t.Fatal(err)
	}
	if re.Status != messagePending || re.EventID != eventID || string(re.PayloadRaw) != string(original.PayloadRaw) {
		t.Fatalf("managed outbox requeue=%+v", re)
	}
}

// ---------------------------------------------------------------------------
// Fix round 1

// Test6b2aFix1SchedulingGeneratedContract pins that create/reprice/recovery all
// generate the exact same deadline payload/event-id/topic/due/occurred contract
// after consolidating the scheduling body into one authoritative function.
func Test6b2aFix1SchedulingGeneratedContract(t *testing.T) {
	s := t6b2aStore(t)
	ord, f := t6b2aPromotionOrder(t, s)
	D := time.UnixMilli(f.deadline())
	// Create-time scheduling (promotion): quote deadline at D, payment at D+30m,
	// both stamped with the quote's CreatedAtMS.
	q1 := t6b2aQuoteRow(t, s, ord.OrderNo, 1)
	for _, tc := range []struct {
		taskType string
		dueMS    int64
	}{
		{quoteTaskDeadline, D.UnixMilli()},
		{quoteTaskPaymentTimeout, D.Add(30 * time.Minute).UnixMilli()},
	} {
		d := deadlineRowFor(t, s, ord.OrderNo, tc.taskType, 1)
		var out messageOutboxRow
		eventID := fmt.Sprintf("order.deadline:%d:%d", d.ID, d.Generation)
		if err := s.db.Where("event_id=?", eventID).Take(&out).Error; err != nil {
			t.Fatalf("create outbox %s: %v", eventID, err)
		}
		want, _ := marshalDeadlinePayload(d.ID, d.Generation, tc.taskType, 1)
		if out.EventType != "order.deadline" || out.Topic != "mall_order_deadlines_v1" || out.DeliverAt != tc.dueMS ||
			out.OccurredAtMs != q1.CreatedAtMS || string(out.PayloadRaw) != string(want) {
			t.Fatalf("create outbox %s = %+v want due=%d occurred=%d", tc.taskType, out, tc.dueMS, q1.CreatedAtMS)
		}
	}
	// Reprice at D appends v2; its scheduling must keep the same contract with the
	// v2 quote instant as occurred.
	s.now = func() time.Time { return D }
	qd := deadlineRowFor(t, s, ord.OrderNo, quoteTaskDeadline, 1)
	if err := s.ProcessDeadlineByID(context.Background(), qd.ID, qd.Generation); err != nil {
		t.Fatal(err)
	}
	q2 := t6b2aQuoteRow(t, s, ord.OrderNo, 2)
	pt2 := deadlineRowFor(t, s, ord.OrderNo, quoteTaskPaymentTimeout, 2)
	var out2 messageOutboxRow
	eventID2 := fmt.Sprintf("order.deadline:%d:%d", pt2.ID, pt2.Generation)
	if err := s.db.Where("event_id=?", eventID2).Take(&out2).Error; err != nil {
		t.Fatal(err)
	}
	want2, _ := marshalDeadlinePayload(pt2.ID, pt2.Generation, quoteTaskPaymentTimeout, 2)
	if out2.DeliverAt != D.Add(30*time.Minute).UnixMilli() || out2.OccurredAtMs != q2.CreatedAtMS || string(out2.PayloadRaw) != string(want2) {
		t.Fatalf("reprice outbox=%+v want due=%d occurred=%d", out2, D.Add(30*time.Minute).UnixMilli(), q2.CreatedAtMS)
	}
}

// Test6b2aFix1BackfillSkipsClosedAfterRefresh proves the recovery backfill does
// not schedule new pending deadlines/outbox for an order that the refresh closes.
func Test6b2aFix1BackfillSkipsClosedAfterRefresh(t *testing.T) {
	s := t6b2aStore(t)
	ord, f := t6b2aPromotionOrder(t, s)
	D := time.UnixMilli(f.deadline())
	// Remove the current deadlines/outbox so the backfill would normally fill them.
	for _, stmt := range []string{"DELETE FROM mall_deadline_tasks WHERE order_no=?", "DELETE FROM mall_message_outbox WHERE aggregate_id=?"} {
		if err := s.db.Exec(stmt, ord.OrderNo).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Recover after the final payment deadline: the refresh closes the order.
	s.now = func() time.Time { return D.Add(30*time.Minute + time.Minute) }
	if err := s.RunDueOrderTasks(context.Background(), s.clock(), 10); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if row := orderByNo(t, s, ord.OrderNo); row.Status != orderStatusClosed {
		t.Fatalf("order not closed by recovery refresh: %+v", row)
	}
	// No newly pending managed timeout deadlines or deadline outbox for the closed
	// order; only the single order.closed event may exist.
	var deadlineRows, deadlineOutbox int64
	if err := s.db.Table("mall_deadline_tasks").Where("order_no=? AND status=?", ord.OrderNo, deadlinePending).Count(&deadlineRows).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Table("mall_message_outbox").Where("aggregate_id=? AND event_type='order.deadline'", ord.OrderNo).Count(&deadlineOutbox).Error; err != nil {
		t.Fatal(err)
	}
	if deadlineRows != 0 || deadlineOutbox != 0 {
		t.Fatalf("closed order got pending deadlines=%d outbox=%d", deadlineRows, deadlineOutbox)
	}
	if n := len(closedEventsOf(t, s, ord.OrderNo)); n != 1 {
		t.Fatalf("closed events=%d want 1", n)
	}
}

// lockWaitPrefixOrder makes one managed order and returns the goods id whose row
// lock the I2 test holds to block the managed goods→activity prefix.
func lockWaitPrefixOrder(t *testing.T, s *Store) (orderNo string, goodsID uint64, f *managedFixture) {
	t.Helper()
	ord, f := t6b2aPromotionOrder(t, s)
	return ord.OrderNo, f.goodsID, f
}

// Test6b2aFix1RequeuePrefixHonorsCallerDeadline proves the operator-requeue lock
// prefix runs on the caller's bounded context: a blocked goods-lock acquisition
// (a test callback holds the prefix's first lock query until either the caller ctx
// fires or the test releases it) makes the requeue return a deadline error
// promptly instead of blocking to the lock timeout. The pre-fix
// context.Background() prefix cannot observe cancellation, so it would not return
// until the test releases the block (RED). Both envelope-requeue entrypoints are
// exercised, and zero audit/receipt/outbox business writes must remain.
func Test6b2aFix1RequeuePrefixHonorsCallerDeadline(t *testing.T) {
	for _, entry := range []string{"failed_message", "message_outbox"} {
		t.Run(entry, func(t *testing.T) {
			s := t6b2aStore(t)
			ord, _ := t6b2aPromotionOrder(t, s)
			pt := deadlineRowFor(t, s, ord.OrderNo, quoteTaskPaymentTimeout, 1)
			var original messageOutboxRow
			eventID := fmt.Sprintf("order.deadline:%d:%d", pt.ID, pt.Generation)
			if err := s.db.Where("event_id=?", eventID).Take(&original).Error; err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(original.envelope())
			if err != nil {
				t.Fatal(err)
			}

			// A blocker callback on the prefix's origin pre-read: it holds that query
			// until the caller ctx is done OR the test releases it. This stands in
			// for a contended InnoDB row lock, deterministically and with no sleep.
			// The origin pre-read is the query the prefix runs on the EXPLICIT ctx
			// argument (tx.WithContext(ctx)); a context.Background() prefix (pre-fix)
			// cannot observe the caller deadline and only returns on the test release
			// (RED), while a caller-ctx prefix aborts promptly.
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			abortedByCtx := make(chan bool, 1)
			var blocked atomic.Bool
			block := func(tx *gorm.DB) {
				// Block only the FIRST origin read (the pre-read); later reads under
				// lock pass through.
				if tx.Statement.Table != "mall_order_origins" || !blocked.CompareAndSwap(false, true) {
					return
				}
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-tx.Statement.Context.Done():
					abortedByCtx <- true
				case <-release:
					abortedByCtx <- false
				}
			}
			if err := s.db.Callback().Query().Before("gorm:query").Register("task6b2a-fix1-origin-block", block); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.db.Callback().Query().Remove("task6b2a-fix1-origin-block") })
			released := false
			doRelease := func() {
				if !released {
					released = true
					close(release)
				}
			}
			t.Cleanup(doRelease)

			var targetID uint64
			switch entry {
			case "failed_message":
				if err := s.db.Exec("DELETE FROM mall_message_outbox WHERE event_id=?", eventID).Error; err != nil {
					t.Fatal(err)
				}
				targetID = isolatedRaw(t, s, "mall_order_work_v1", eventID, body)
			case "message_outbox":
				targetID = original.ID
				if err := s.db.Model(&messageOutboxRow{}).Where("id=?", original.ID).Update("status", messageFailed).Error; err != nil {
					t.Fatal(err)
				}
			}

			callCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				if entry == "failed_message" {
					done <- s.RequeueFailedMessage(callCtx, targetID, 0, "ops", "bounded")
				} else {
					done <- s.RequeueMessageOutbox(callCtx, targetID, original.Generation, "ops", "bounded")
				}
			}()
			// Wait until the requeue has entered the goods lock query (bounded).
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				doRelease()
				t.Fatal("requeue never reached the origin pre-read (test setup)")
			}
			// The requeue must return promptly once the caller deadline fires.
			var gotErr error
			select {
			case gotErr = <-done:
			case <-time.After(2 * time.Second):
				doRelease()
				t.Fatal("requeue blocked past the caller deadline: prefix ignored cancellation")
			}
			if got := <-abortedByCtx; !got {
				doRelease()
				t.Fatal("goods lock query was released by the test, not aborted by the caller ctx")
			}
			doRelease()
			if gotErr == nil {
				t.Fatal("contended requeue returned success instead of a deadline/cancel error")
			}
			if !errors.Is(gotErr, context.DeadlineExceeded) && !errors.Is(gotErr, context.Canceled) {
				t.Fatalf("requeue error lost caller ctx chain: %v", gotErr)
			}
			// Zero business/audit/receipt effect on the requeued target.
			switch entry {
			case "failed_message":
				var m failedMessageRow
				if err := s.db.Where("id=?", targetID).Take(&m).Error; err != nil {
					t.Fatal(err)
				}
				if m.Status != messagePending {
					t.Fatalf("failed message mutated on deadline: status=%d", m.Status)
				}
			case "message_outbox":
				var m messageOutboxRow
				if err := s.db.Where("id=?", targetID).Take(&m).Error; err != nil {
					t.Fatal(err)
				}
				if m.Status != messageFailed {
					t.Fatalf("outbox mutated on deadline: status=%d", m.Status)
				}
			}
			var audits int64
			if err := s.db.Table("mall_task_audits").Where("message_id=?", fmt.Sprint(targetID)).Count(&audits).Error; err != nil {
				t.Fatal(err)
			}
			if audits != 0 {
				t.Fatalf("deadline-failed requeue wrote %d audits for its target", audits)
			}
		})
	}
}

// compile guard for the envelope helper used only in some subtests.
var _ = mallmq.Envelope{}
