// Task4a round-2 tests: keyset cursor liveness (NB-1). Owned disposable schema.
package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
)

// paidFulfillmentOrder creates a paid cart order with one pending fulfillment
// task and returns that task row.
func paidFulfillmentOrder(t *testing.T, s *Store, ctx context.Context, idem string) (*Order, executionTaskRow) {
	t.Helper()
	o, err := s.CreateCartOrder(ctx, testTenantA, idem, []Line{{GoodsID: 113, Qty: 1}})
	if err != nil {
		t.Fatalf("CreateCartOrder: %v", err)
	}
	if err := s.MarkPaidTx(ctx, Callback{OrderNo: o.OrderNo, Provider: "mock", TradeNo: "t-" + idem, Paid: true, AmountCent: o.AmountCent}); err != nil {
		t.Fatalf("MarkPaidTx: %v", err)
	}
	var task executionTaskRow
	if err := s.db.Where("order_no = ?", o.OrderNo).First(&task).Error; err != nil {
		t.Fatalf("load task: %v", err)
	}
	return o, task
}

// NB-1: a saturated missing-deadline batch with one transient failure, then an
// empty tail, must wrap and retry the failed order on a later pass.
func TestTask4aFix2MissingDeadlineWrapsOnEmptyTail(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	const limit = 3
	var orderNos []string
	for i := 0; i < limit; i++ {
		o, err := s.CreateCartOrder(ctx, testTenantA, "t4af2-missing-"+uitoa(uint64(i)), []Line{{GoodsID: 113, Qty: 1}})
		if err != nil {
			t.Fatal(err)
		}
		orderNos = append(orderNos, o.OrderNo)
		if err := s.db.Exec("DELETE FROM mall_deadline_tasks WHERE order_no = ?", o.OrderNo).Error; err != nil {
			t.Fatal(err)
		}
	}
	// The lowest order fails while the batch is saturated (N == limit).
	if err := s.db.Exec("CREATE TRIGGER t4af2_reject_deadline BEFORE INSERT ON mall_deadline_tasks FOR EACH ROW BEGIN IF NEW.order_no = '" + orderNos[0] + "' THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='injected deadline failure'; END IF; END").Error; err != nil {
		t.Fatalf("trigger: %v", err)
	}
	if err := s.RunDueOrderTasks(ctx, time.Now(), limit); err == nil {
		t.Fatal("injected failure not reported")
	}
	var failedN int64
	if err := s.db.Model(&deadlineRow{}).Where("order_no = ?", orderNos[0]).Count(&failedN).Error; err != nil {
		t.Fatal(err)
	}
	if failedN != 0 {
		t.Fatal("test premise wrong: failing order scheduled")
	}
	if err := s.db.Exec("DROP TRIGGER t4af2_reject_deadline").Error; err != nil {
		t.Fatal(err)
	}
	// The failure cleared. The saturated pass advanced the cursor to the tail;
	// an empty next batch must wrap and a later pass must retry the failed order.
	for i := 0; i < 3; i++ {
		_ = s.RunDueOrderTasks(ctx, time.Now(), limit)
		var n int64
		if err := s.db.Model(&deadlineRow{}).Where("order_no = ?", orderNos[0]).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			break
		}
	}
	var got int64
	if err := s.db.Model(&deadlineRow{}).Where("order_no = ?", orderNos[0]).Count(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("failed order stranded: empty tail did not wrap (scheduled=%d)", got)
	}
}

// NB-1: a saturated pending-fulfillment batch with one failing task, then an
// empty tail, must wrap and revisit the failed task (never strand it).
func TestTask4aFix2PendingFulfillmentWrapsOnEmptyTail(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	const limit = 3
	var tasks []executionTaskRow
	for i := 0; i < limit; i++ {
		_, task := paidFulfillmentOrder(t, s, ctx, "t4af2-pf-"+uitoa(uint64(i)))
		tasks = append(tasks, task)
	}
	// A real DB error on the lowest task makes its execution fail while the
	// batch is saturated. A callback injects the error once, then clears.
	const cb = "t4af2:fail-once"
	fired := false
	if err := s.db.Callback().Update().Before("gorm:update").Register(cb, func(tx *gorm.DB) {
		if !fired && tx.Statement.Table == "fulfillment_tasks" {
			fired = true
			tx.AddError(errors.New("injected task failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.db.Callback().Update().Remove(cb) }()
	if err := s.RunDueOrderTasks(ctx, time.Now(), limit); err == nil {
		t.Fatal("injected task failure not reported")
	}
	// The failed task must still be pending (not done) and later be retried.
	stranded := false
	for i := 0; i < 4; i++ {
		_ = s.RunDueOrderTasks(ctx, time.Now(), limit)
		row := taskByID(t, s, tasks[0].ID)
		if row.Status == taskStatusDone {
			stranded = false
			break
		}
		stranded = true
	}
	if stranded {
		t.Fatalf("failed pending task stranded after empty tail: %+v", taskByID(t, s, tasks[0].ID))
	}
}

// NB-1: a saturated pending-deadline batch with one transient failure, then an
// empty tail, must wrap and retry the failed deadline (never strand it).
func TestTask4aFix2PendingDeadlineWrapsOnEmptyTail(t *testing.T) {
	s := ownedTaskStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	// Mutable store clock: created/due stay coherent, and advancing past due is
	// deterministic (no sleep).
	base := time.Now().Truncate(time.Millisecond)
	current := base
	s.now = func() time.Time { return current }
	const limit = 3
	var orderNos []string
	for i := 0; i < limit; i++ {
		o, _ := createdOrderWithDeadline(t, s, ctx, "t4af2-pdw-"+uitoa(uint64(i)))
		orderNos = append(orderNos, o.OrderNo)
		// Remove the original DELAY outbox row so closing (NORMAL work under the
		// same event id) does not collide with the still-present DELAY row.
		if err := s.db.Exec("DELETE FROM mall_message_outbox WHERE aggregate_id = ?", o.OrderNo).Error; err != nil {
			t.Fatal(err)
		}
	}
	current = base.Add(orderTimeout + time.Second)
	// A real DB error on the lowest deadline's close makes it fail while the
	// batch is saturated. A callback injects the error once, then clears.
	const cb = "t4af2:pd-fail-once"
	fired := false
	if err := s.db.Callback().Update().Before("gorm:update").Register(cb, func(tx *gorm.DB) {
		if !fired && tx.Statement.Table == "mall_orders" {
			fired = true
			tx.AddError(errors.New("injected deadline close failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.db.Callback().Update().Remove(cb) }()
	if err := s.RunDueOrderTasks(ctx, current, limit); err == nil {
		t.Fatal("injected deadline failure not reported")
	}
	// The failed deadline must remain pending and be retried on a later pass
	// (empty tail wraps the cursor); it must not be stranded past the cursor.
	var firstClosed bool
	for i := 0; i < 4; i++ {
		_ = s.RunDueOrderTasks(ctx, current, limit)
		if row := orderByNo(t, s, orderNos[0]); row.Status == orderStatusClosed {
			firstClosed = true
			break
		}
	}
	if !firstClosed {
		t.Fatalf("failed deadline stranded after empty tail: %+v", orderByNo(t, s, orderNos[0]))
	}
}

// NB-1: a cancelled context must not let a cursor skip unvisited work.
func TestTask4aFix2ContextCancelDoesNotSkip(t *testing.T) {
	s := ownedTaskStore(t)
	cleanupTenant(t, s, testTenantA)
	s.rocketMQTasks = true
	var orderNos []string
	for i := 0; i < 3; i++ {
		o, err := s.CreateCartOrder(context.Background(), testTenantA, "t4af2-ctx-"+uitoa(uint64(i)), []Line{{GoodsID: 113, Qty: 1}})
		if err != nil {
			t.Fatal(err)
		}
		orderNos = append(orderNos, o.OrderNo)
		if err := s.db.Exec("DELETE FROM mall_deadline_tasks WHERE order_no = ?", o.OrderNo).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Cancel before the first sub-scan: the SELECT itself must error (context
	// deadline exceeded) so no cursor advance happens and nothing is skipped.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.RunDueOrderTasks(cctx, time.Now(), 3); err == nil {
		t.Fatal("cancelled context did not surface an error")
	}
	// With a live context every order is still scheduled (no skipped work).
	if err := s.RunDueOrderTasks(context.Background(), time.Now(), 3); err != nil {
		t.Fatalf("live pass: %v", err)
	}
	for _, no := range orderNos {
		var n int64
		if err := s.db.Model(&deadlineRow{}).Where("order_no = ?", no).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("cancelled pass skipped deadline for %s", no)
		}
	}
}
