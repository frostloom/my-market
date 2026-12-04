package main

import (
	"context"
	"github.com/frostloom/my-market/pkg/mallerr"
	billingv1 "github.com/frostloom/my-market/pkg/proto/billing/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"testing"
)

// These assertions use the owned schema provided by scripts/run-order-tests.sh, never live SQL.
func TestTask4FreshExecutionLayout(t *testing.T) {
	s := openOrderTestStore(t)
	var count int
	if err := s.db.WithContext(context.Background()).Raw("SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='fulfillment_tasks' AND column_name IN ('generation','lease_owner','lease_until','effect_state','dependency_attempts')").Scan(&count).Error; err != nil {
		t.Fatal(err)
	}
	var rawColumns int
	if err := s.db.Raw("SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='fulfillment_tasks' AND column_name='execution_payload' AND data_type='longblob' AND is_nullable='NO'").Scan(&rawColumns).Error; err != nil {
		t.Fatal(err)
	}
	var descriptor string
	if err := s.db.Raw("SELECT CONCAT(COALESCE(column_default,'<NULL>'),':',extra) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='fulfillment_tasks' AND column_name='execution_payload'").Scan(&descriptor).Error; err != nil {
		t.Fatal(err)
	}
	t.Logf("execution_payload default/extra=%q", descriptor)
	if rawColumns != 1 {
		t.Fatalf("execution_payload columns=%d want 1", rawColumns)
	}
	if count != 5 {
		t.Fatalf("execution fence columns=%d want 5", count)
	}
}

func TestTask4CreatedHasOriginalDeadline(t *testing.T) {
	s := openOrderTestStore(t)
	s.rocketMQTasks = true
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	snapshotStock(t, s, 101)
	o, err := s.CreateCartOrder(ctx, testTenantA, "task4-deadline", []Line{{GoodsID: 101, Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	var rows []deadlineRow
	if err := s.db.Where("order_no=?", o.OrderNo).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("created deadline rows=%d want 1", len(rows))
	}
	if rows[0].DueAt != o.CreatedAt.Add(orderTimeout).UnixMilli() || rows[0].TaskType != ordinaryPaymentTimeout || rows[0].Version != 1 {
		t.Fatalf("original deadline mismatch: %+v", rows[0])
	}
	again, err := s.CreateCartOrder(ctx, testTenantA, "task4-deadline", []Line{{GoodsID: 101, Qty: 1}})
	if err != nil || again.OrderNo != o.OrderNo {
		t.Fatalf("replay: %v", err)
	}
}

func TestTask4OutboxFailureRollsBackPayment(t *testing.T) {
	s := openOrderTestStore(t)
	s.rocketMQTasks = true
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	snapshotStock(t, s, 101)
	o, err := s.CreateCartOrder(ctx, testTenantA, "task4-rollback", []Line{{GoodsID: 101, Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	// A connection-independent SQL trigger gives an actual in-transaction failure.
	if err := s.db.Exec("CREATE TRIGGER task4_reject_work BEFORE INSERT ON mall_message_outbox FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='task4 injected outbox failure'").Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.db.Exec("DROP TRIGGER task4_reject_work").Error; err != nil {
			t.Error(err)
		}
	})
	if err := s.MarkPaidTx(ctx, Callback{OrderNo: o.OrderNo, Provider: "mock", TradeNo: "task4-rollback", Paid: true, AmountCent: o.AmountCent}); err == nil {
		t.Fatal("expected outbox failure")
	}
	var row orderRow
	if err := s.db.Where("order_no=?", o.OrderNo).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != orderStatusCreated || row.PaidAt != nil {
		t.Fatalf("payment leaked: %+v", row)
	}
	for _, table := range []string{"payment_records", "fulfillment_tasks"} {
		var n int
		if err := s.db.Raw("SELECT COUNT(*) FROM "+table+" WHERE order_no=?", o.OrderNo).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s leaked rows=%d", table, n)
		}
	}
}

func TestTask4CreditFencedAndTerminalReplay(t *testing.T) {
	s := openOrderTestStore(t)
	s.rocketMQTasks = true
	s.billing = &stubBilling{}
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	o, err := s.CreateRechargeOrder(ctx, testTenantA, 201, "task4-credit")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkPaidTx(ctx, Callback{OrderNo: o.OrderNo, Provider: "mock", TradeNo: "task4-credit", Paid: true, AmountCent: o.AmountCent}); err != nil {
		t.Fatal(err)
	}
	var task fulfillmentTaskRow
	if err := s.db.Where("order_no=?", o.OrderNo).First(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessTaskByID(ctx, task.ID, 0); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if err := s.ProcessTaskByID(ctx, task.ID, 0); err != nil {
		t.Fatalf("replay: %v", err)
	}
	calls := s.billing.(*stubBilling).creditCalls()
	if len(calls) != 1 || calls[0].GetRefId() != o.OrderNo+":1" || calls[0].GetRefType() != "mall" {
		t.Fatalf("credit calls=%v", calls)
	}
	var st int
	if err := s.db.Raw("SELECT status FROM fulfillment_tasks WHERE id=?", task.ID).Scan(&st).Error; err != nil {
		t.Fatal(err)
	}
	if st != taskStatusDone {
		t.Fatalf("status=%d", st)
	}
}

func TestTask4RefundUnknownWhileCreditInFlight(t *testing.T) {
	s := openOrderTestStore(t)
	s.rocketMQTasks = true
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	o, err := s.CreateRechargeOrder(ctx, testTenantA, 201, "task4-unknown")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkPaidTx(ctx, Callback{OrderNo: o.OrderNo, Provider: "mock", TradeNo: "task4-unknown", Paid: true, AmountCent: o.AmountCent}); err != nil {
		t.Fatal(err)
	}
	var task executionTaskRow
	if err := s.db.Where("order_no=?", o.OrderNo).First(&task).Error; err != nil {
		t.Fatal(err)
	}
	s.billing = &stubBilling{onCredit: func(_ *billingv1.CreditRequest) {
		var current executionTaskRow
		if err := s.db.Where("id=?", task.ID).First(&current).Error; err != nil {
			t.Fatal(err)
		}
		if current.EffectState != 1 || current.Generation != 1 || current.LeaseUntil == 0 {
			t.Fatalf("effect attempted before durable claim: %+v", current)
		}
		assertMallCode(t, s.RefundPaid(ctx, testTenantA, o.OrderNo), mallerr.CodeFulfillmentInProgress)
	}, creditErr: status.Error(codes.Unavailable, "ambiguous committed response")}
	if err := s.ProcessTaskByID(ctx, task.ID, 0); err == nil {
		t.Fatal("expected dependency error")
	}
	if err := s.db.Where("id=?", task.ID).First(&task).Error; err != nil {
		t.Fatal(err)
	}
	if task.RetryCount != 0 || task.DependencyAttempts != 1 || task.EffectState != 1 {
		t.Fatalf("dependency consumed poison budget/cleared unknown: %+v", task)
	}
	assertMallCode(t, s.RefundPaid(ctx, testTenantA, o.OrderNo), mallerr.CodeFulfillmentInProgress)
}

func TestTask4PaidHasDurableWork(t *testing.T) {
	s := openOrderTestStore(t)
	s.rocketMQTasks = true
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	snapshotStock(t, s, 101)
	o, err := s.CreateCartOrder(ctx, testTenantA, "task4-durable", []Line{{GoodsID: 101, Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.MarkPaidTx(ctx, Callback{OrderNo: o.OrderNo, Provider: "mock", TradeNo: "task4-durable", Paid: true, AmountCent: o.AmountCent}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s.db.Raw("SELECT COUNT(*) FROM mall_message_outbox WHERE aggregate_id=? AND event_type='order.fulfillment'", o.OrderNo).Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("paid fulfillment durable messages=%d want 1", n)
	}
}
