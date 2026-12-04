package main

// Task7a focused tests: durable channel-refund intent, mock adapter ledger,
// lease-fenced execution and schema validation. Every fixture runs only in an
// explicitly owned random schema (MARKET_MYSQL_DSN market_rmq_order_<32hex>);
// no live market/private stack row or real payment is touched.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"gorm.io/gorm"
)

func task7aStore(t *testing.T) *Store {
	t.Helper()
	s := ownedManagedStore(t)
	s.providerRefundEnabled = true
	s.providerRefunds = map[string]ProviderRefund{"mock": NewMockProviderRefund(s.db)}
	return s
}

func task7aCallback(orderNo, provider, trade string, amount int64, tenant uint64, paid bool) []byte {
	raw, err := json.Marshal(Callback{OrderNo: orderNo, Provider: provider, TradeNo: trade,
		Paid: paid, AmountCent: amount, SignatureVerified: true, TenantID: tenant})
	if err != nil {
		panic(err)
	}
	return raw
}

// task7aInsertPayment writes one owned payment row bound to the current quote.
func task7aInsertPayment(t *testing.T, s *Store, orderNo, trade string, status int8, amount int64, version uint64) managedPaymentRow {
	t.Helper()
	rec := managedPaymentRow{OrderNo: orderNo, Provider: "mock", ProviderTradeNo: trade,
		Status: status, AmountCent: amount, QuoteVersion: version}
	if err := s.db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	return rec
}

func task7aEnqueue(t *testing.T, s *Store, req ProviderRefundRequest) (uint64, error) {
	t.Helper()
	var id uint64
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var e error
		id, e = s.EnqueueProviderRefundTx(context.Background(), tx, req, s.clock())
		return e
	})
	return id, err
}

func task7aRefundRow(t *testing.T, s *Store, id uint64) providerRefundRow {
	t.Helper()
	var row providerRefundRow
	if err := s.db.Where("id=?", id).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func task7aPaymentStatus(t *testing.T, s *Store, id uint64) int8 {
	t.Helper()
	var st int8
	if err := s.db.Raw("SELECT status FROM payment_records WHERE id=?", id).Scan(&st).Error; err != nil {
		t.Fatal(err)
	}
	return st
}

func task7aMockLedgerCount(t *testing.T, s *Store, refundID string) int64 {
	t.Helper()
	var n int64
	if err := s.db.Table("mall_mock_provider_refunds").Where("refund_id=?", refundID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func task7aOutbox(t *testing.T, s *Store, orderNo string) []messageOutboxRow {
	t.Helper()
	var rows []messageOutboxRow
	if err := s.db.Where("aggregate_id=? AND event_type='order.provider_refund'", orderNo).Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

// ---------------------------------------------------------------------------
// Intent atomicity and no-fake-refunded

func TestTask7aPendingIntentNotFakeRefundedThenMockLedgerCompletes(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-a", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-a", ord.AmountCent, ord.TenantID, true)

	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-a",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	intent := task7aRefundRow(t, s, id)
	if intent.Status != providerRefundPending || intent.Generation != 0 || intent.AttemptCount != 0 {
		t.Fatalf("intent=%+v", intent)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefundPending {
		t.Fatalf("payment status=%d want 6", got)
	}
	if row := managedOrderOf(t, s, ord.OrderNo); row.Status != orderStatusCreated {
		t.Fatalf("enqueue mutated order: %+v", row)
	}
	events := task7aOutbox(t, s, ord.OrderNo)
	if len(events) != 1 || events[0].EventType != "order.provider_refund" || events[0].Topic != "mall_order_work_v1" ||
		events[0].EventID != fmt.Sprintf("order.provider_refund:%d:0", id) || string(events[0].PayloadRaw) != fmt.Sprintf(`{"task_id":%d,"generation":0}`, id) {
		t.Fatalf("outbox=%+v", events)
	}
	if task7aMockLedgerCount(t, s, intent.RefundID) != 0 {
		t.Fatal("enqueue fabricated a mock execution row")
	}
	// No actual refund before the adapter really runs.
	if got := task7aPaymentStatus(t, s, pay.ID); got == paymentStatusRefunded {
		t.Fatal("pending intent faked refunded")
	}

	if err := s.RunProviderRefund(context.Background(), id, 0); err != nil {
		t.Fatalf("run: %v", err)
	}
	if task7aMockLedgerCount(t, s, intent.RefundID) != 1 {
		t.Fatal("mock adapter ledger missing actual execution")
	}
	if got := task7aRefundRow(t, s, id).Status; got != providerRefundConfirmed {
		t.Fatalf("intent status=%d want 2", got)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefunded {
		t.Fatalf("payment status=%d want 4", got)
	}
	if row := managedOrderOf(t, s, ord.OrderNo); row.Status != orderStatusCreated {
		t.Fatalf("completion mutated order: %+v", row)
	}
	// Replay is idempotent: one ledger row, no double refund.
	if err := s.RunProviderRefund(context.Background(), id, 0); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if task7aMockLedgerCount(t, s, intent.RefundID) != 1 {
		t.Fatal("replay duplicated mock refund")
	}
}

func TestTask7aAdapterFailureKeepsPending(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-b", paymentStatusFailed, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-b", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-b",
		AmountCent: ord.AmountCent, Reason: reasonWrongAmount, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	s.providerRefunds["mock"] = stubProviderRefund{err: errors.New("provider down")}
	before := s.clock()
	s.now = func() time.Time { return before }
	if err := s.RunProviderRefund(context.Background(), id, 0); err == nil {
		t.Fatal("adapter failure reported success")
	}
	row := task7aRefundRow(t, s, id)
	if row.Status != providerRefundPending || row.AttemptCount != 1 || row.LeaseOwner != "" || row.LeaseUntil != 0 || row.NextRunAt <= before.UnixMilli() {
		t.Fatalf("failed run row=%+v", row)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefundPending {
		t.Fatalf("payment status=%d", got)
	}
}

func TestTask7aDuplicateSameTradeAndRefIsOneRow(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-c", paymentStatusCreated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-c", ord.AmountCent, ord.TenantID, true)
	req := ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID, PaymentRecordID: pay.ID,
		QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-c", AmountCent: ord.AmountCent,
		Reason: reasonOrderTerminal, CallbackRaw: raw}
	first, err := task7aEnqueue(t, s, req)
	if err != nil {
		t.Fatal(err)
	}
	second, err := task7aEnqueue(t, s, req)
	if err != nil || second != first {
		t.Fatalf("idempotent replay id=%d/%d err=%v", first, second, err)
	}
	var intents, events int64
	_ = s.db.Table("mall_provider_refunds").Where("provider=? AND provider_trade_no=?", "mock", "task71-trade-c").Count(&intents).Error
	_ = s.db.Table("mall_message_outbox").Where("event_type='order.provider_refund' AND aggregate_id=?", ord.OrderNo).Count(&events).Error
	if intents != 1 || events != 1 {
		t.Fatalf("intents=%d events=%d", intents, events)
	}
}

func TestTask7aConflictingReuseNeverOverwritesFirstEvidence(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-d", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-d", ord.AmountCent, ord.TenantID, true)
	req := ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID, PaymentRecordID: pay.ID,
		QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-d", AmountCent: ord.AmountCent,
		Reason: reasonOldQuote, CallbackRaw: raw}
	id, err := task7aEnqueue(t, s, req)
	if err != nil {
		t.Fatal(err)
	}
	first := task7aRefundRow(t, s, id)

	// Different charged amount: explicit conflict, first row untouched.
	raw2 := task7aCallback(ord.OrderNo, "mock", "task71-trade-d", ord.AmountCent-1, ord.TenantID, true)
	req2 := req
	req2.AmountCent = ord.AmountCent - 1
	req2.CallbackRaw = raw2
	if _, err := task7aEnqueue(t, s, req2); !errors.Is(err, ErrProviderRefundConflict) {
		t.Fatalf("amount conflict err=%v", err)
	}
	// Same trade, different owner: explicit conflict, first row untouched.
	req3 := req
	req3.PaymentRecordID = pay.ID + 1000
	if _, err := task7aEnqueue(t, s, req3); !errors.Is(err, ErrProviderRefundConflict) {
		t.Fatalf("owner conflict err=%v", err)
	}
	after := task7aRefundRow(t, s, id)
	if after.AmountCent != first.AmountCent || string(after.CallbackRaw) != string(first.CallbackRaw) || after.RefundID != first.RefundID {
		t.Fatalf("first evidence overwritten: %+v", after)
	}
	// Wrong tenant is rejected as not-found, no orphan refund.
	bad := req
	bad.TenantID = ord.TenantID + 1
	bad.Provider, bad.TradeNo = "mock", "task71-trade-other"
	bad.CallbackRaw = task7aCallback(ord.OrderNo, "mock", "task71-trade-other", ord.AmountCent, bad.TenantID, true)
	if _, err := task7aEnqueue(t, s, bad); err == nil {
		t.Fatal("wrong tenant accepted")
	}
}

func TestTask7aUnknownProviderAndTradeAreManualWithZeroAdapterCalls(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	var calls int32
	s.providerRefunds["mock"] = stubProviderRefund{fn: func(context.Context, string, int64, string) error { atomic.AddInt32(&calls, 1); return nil }}

	// Unknown trade: no payment anchor, manual review, no outbox/adapter.
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-unknown", 100, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		Provider: "mock", TradeNo: "task71-trade-unknown", AmountCent: 100, Reason: reasonUnknownTrade, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundManual || row.PaymentRecordID != 0 || row.QuoteVersion != 0 {
		t.Fatalf("unknown trade row=%+v", row)
	}
	if len(task7aOutbox(t, s, ord.OrderNo)) != 0 {
		t.Fatal("manual review generated an execution message")
	}
	if err := s.RunProviderRefund(context.Background(), id, 0); err == nil {
		t.Fatal("manual review was auto-executed")
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatal("manual review called the adapter")
	}

	// Known trade but unsupported provider: manual, no adapter fallback. The
	// payment row itself carries the stripe provider so the anchor is exact.
	pay := managedPaymentRow{OrderNo: ord.OrderNo, Provider: "stripe", ProviderTradeNo: "task71-trade-stripe",
		Status: paymentStatusInvalidated, AmountCent: ord.AmountCent, QuoteVersion: 1}
	if err := s.db.Create(&pay).Error; err != nil {
		t.Fatal(err)
	}
	raw2 := task7aCallback(ord.OrderNo, "stripe", "task71-trade-stripe", ord.AmountCent, ord.TenantID, true)
	id2, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "stripe", TradeNo: "task71-trade-stripe",
		AmountCent: ord.AmountCent, Reason: reasonReceiptConflict, CallbackRaw: raw2})
	if err != nil {
		t.Fatal(err)
	}
	if row := task7aRefundRow(t, s, id2); row.Status != providerRefundManual {
		t.Fatalf("unsupported provider row=%+v", row)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got == paymentStatusRefundPending || got == paymentStatusRefunded {
		t.Fatalf("manual review faked payment state %d", got)
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatal("unsupported provider called the adapter")
	}
}

func TestTask7aWrongAmountRefundsChargedAndPreservesOriginal(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	// The original payment row carries the pre-adjudication amount; the verified
	// callback charged a different amount (wrong-amount refund).
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-wrong", paymentStatusInvalidated, ord.AmountCent+7, 1)
	charged := ord.AmountCent
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-wrong", charged, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-wrong",
		AmountCent: charged, Reason: reasonWrongAmount, CallbackRaw: raw})
	if err != nil {
		t.Fatalf("wrong-amount enqueue: %v", err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundPending || row.AmountCent != charged {
		t.Fatalf("wrong-amount row=%+v", row)
	}
	// The original payment amount/version are preserved, not overwritten.
	var origAmount int64
	var origVersion uint64
	if err := s.db.Raw("SELECT amount_cent,quote_version FROM payment_records WHERE id=?", pay.ID).Row().Scan(&origAmount, &origVersion); err != nil {
		t.Fatal(err)
	}
	if origAmount != ord.AmountCent+7 || origVersion != 1 {
		t.Fatalf("original payment mutated: amount=%d version=%d", origAmount, origVersion)
	}
	if err := s.RunProviderRefund(context.Background(), id, 0); err != nil {
		t.Fatal(err)
	}
	var ledgerAmount int64
	if err := s.db.Raw("SELECT amount_cent FROM mall_mock_provider_refunds WHERE refund_id=?", task7aRefundRow(t, s, id).RefundID).Scan(&ledgerAmount).Error; err != nil || ledgerAmount != charged {
		t.Fatalf("mock ledger amount=%d want %d (%v)", ledgerAmount, charged, err)
	}
}

func TestTask7aPaidMainTradeIsNotAutoRefunded(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-paid", paymentStatusPaid, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-paid", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-paid",
		AmountCent: ord.AmountCent, Reason: reasonReceiptConflict, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundManual {
		t.Fatalf("paid main trade auto-refunded: %+v", row)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusPaid {
		t.Fatalf("paid main trade mutated to %d", got)
	}
	if len(task7aOutbox(t, s, ord.OrderNo)) != 0 {
		t.Fatal("paid main trade generated a refund message")
	}
}

func TestTask7aCallerRollbackLeavesNoIntentPaymentOrOutbox(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-rollback", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-rollback", ord.AmountCent, ord.TenantID, true)
	rollback := errors.New("caller rollback")
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if _, e := s.EnqueueProviderRefundTx(context.Background(), tx, ProviderRefundRequest{OrderNo: ord.OrderNo,
			TenantID: ord.TenantID, PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock",
			TradeNo: "task71-trade-rollback", AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw}, s.clock()); e != nil {
			return e
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rollback err=%v", err)
	}
	for _, table := range []string{"mall_provider_refunds"} {
		var n int64
		if err := s.db.Table(table).Where("order_no=?", ord.OrderNo).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s not rolled back: %d", table, n)
		}
	}
	var events int64
	if err := s.db.Table("mall_message_outbox").Where("aggregate_id=? AND event_type='order.provider_refund'", ord.OrderNo).Count(&events).Error; err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Fatalf("provider-refund outbox not rolled back: %d", events)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusInvalidated {
		t.Fatalf("payment rolled back to %d", got)
	}
}

// ---------------------------------------------------------------------------
// Execution fencing

func TestTask7aAdapterCallRunsWithoutSQLRowLocks(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-lock", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-lock", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-lock",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	var lockedErr error
	s.providerRefunds["mock"] = stubProviderRefund{fn: func(ctx context.Context, trade string, amount int64, refundID string) error {
		// A separate connection must be able to lock the order row while the
		// adapter call is in flight: no SQL transaction is held across the RPC.
		lockCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		var id uint64
		lockedErr = s.db.WithContext(lockCtx).Raw("SELECT id FROM mall_orders WHERE order_no=? FOR UPDATE NOWAIT", ord.OrderNo).Scan(&id).Error
		return nil
	}}
	if err := s.RunProviderRefund(context.Background(), id, 0); err != nil {
		t.Fatal(err)
	}
	if lockedErr != nil {
		t.Fatalf("adapter ran with SQL row locks held: %v", lockedErr)
	}
}

func TestTask7aProviderCommitThenReplayUsesSameRefundID(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-replay", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-replay", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-replay",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	intent := task7aRefundRow(t, s, id)
	// Simulate a provider commit whose SQL finish was lost: the ledger already
	// holds the real execution and the intent is still pending.
	if err := NewMockProviderRefund(s.db).Refund(context.Background(), intent.ProviderTradeNo, intent.AmountCent, intent.RefundID); err != nil {
		t.Fatal(err)
	}
	if err := s.RunProviderRefund(context.Background(), id, 0); err != nil {
		t.Fatalf("replay after provider commit: %v", err)
	}
	if task7aMockLedgerCount(t, s, intent.RefundID) != 1 {
		t.Fatal("same refund ID duplicated the mock ledger")
	}
	if got := task7aRefundRow(t, s, id).Status; got != providerRefundConfirmed {
		t.Fatalf("status=%d want 2", got)
	}
}

func TestTask7aStaleAndFutureGenerationDoNotOverwrite(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-gen", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-gen", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-gen",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	// A different owner already claimed generation 1.
	now := s.clock().UnixMilli()
	if err := s.db.Exec("UPDATE mall_provider_refunds SET generation=1, lease_owner='other', lease_until=? WHERE id=?", now+30000, id).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RunProviderRefund(context.Background(), id, 0); err != nil {
		t.Fatalf("stale generation: %v", err)
	}
	if row := task7aRefundRow(t, s, id); row.Generation != 1 || row.LeaseOwner != "other" || row.Status != providerRefundPending {
		t.Fatalf("stale generation mutated row: %+v", row)
	}
	if err := s.RunProviderRefund(context.Background(), id, 2); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("future generation err=%v", err)
	}
	// Expired lease is reclaimable by the current generation.
	if err := s.db.Exec("UPDATE mall_provider_refunds SET lease_until=? WHERE id=?", now-1, id).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RunProviderRefund(context.Background(), id, 1); err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundConfirmed || row.Generation != 2 {
		t.Fatalf("reclaim row=%+v", row)
	}
	// Old loser cannot overwrite the confirmed result.
	if err := s.RunProviderRefund(context.Background(), id, 1); err != nil {
		t.Fatalf("old loser: %v", err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundConfirmed || row.Generation != 2 {
		t.Fatalf("old loser overwrote: %+v", row)
	}
}

func TestTask7aCounterOverflowAndDependencyRetry(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-overflow", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-overflow", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-overflow",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	now := s.clock().UnixMilli()
	if err := s.db.Exec("UPDATE mall_provider_refunds SET generation=?, lease_until=? WHERE id=?", ^uint64(0), now-1, id).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RunProviderRefund(context.Background(), id, ^uint64(0)); err == nil || errors.Is(err, ErrTaskLeaseLost) || errors.Is(err, ErrTaskConflict) {
		t.Fatalf("counter overflow err=%v", err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundPending || row.Generation != ^uint64(0) || row.AttemptCount != 0 {
		t.Fatalf("overflow row=%+v", row)
	}

	// Dependency errors keep retrying past the legacy 5-attempt poison budget.
	if err := s.db.Exec("UPDATE mall_provider_refunds SET generation=0, attempt_count=0, lease_owner='', lease_until=0, next_run_at=? WHERE id=?", now, id).Error; err != nil {
		t.Fatal(err)
	}
	s.providerRefunds["mock"] = stubProviderRefund{err: errors.New("dependency")}
	clock := s.clock()
	for i := 0; i < 6; i++ {
		s.now = func() time.Time { return clock }
		expected := task7aRefundRow(t, s, id).Generation
		if err := s.RunProviderRefund(context.Background(), id, expected); err == nil {
			t.Fatalf("attempt %d unexpectedly succeeded", i)
		}
		row := task7aRefundRow(t, s, id)
		if row.Status != providerRefundPending || row.AttemptCount != uint64(i+1) || row.Generation != expected+1 {
			t.Fatalf("attempt %d row=%+v", i, row)
		}
		if row.NextRunAt <= clock.UnixMilli() || row.NextRunAt-clock.UnixMilli() > providerRefundBackoffCap.Milliseconds() {
			t.Fatalf("attempt %d backoff=%d", i, row.NextRunAt-clock.UnixMilli())
		}
		clock = time.UnixMilli(row.NextRunAt)
	}
}

// ---------------------------------------------------------------------------
// Input validation

func TestTask7aRejectsUnverifiedCallbackEvidence(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-bad", paymentStatusInvalidated, ord.AmountCent, 1)
	base := ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID, PaymentRecordID: pay.ID,
		QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-bad", AmountCent: ord.AmountCent, Reason: reasonOldQuote}
	cases := map[string][]byte{
		"not-json":     []byte(`not json`),
		"null":         []byte(`null`),
		"paid-false":   task7aCallback(ord.OrderNo, "mock", "task71-trade-bad", ord.AmountCent, ord.TenantID, false),
		"unknown":      []byte(`{"OrderNo":"` + ord.OrderNo + `","Provider":"mock","TradeNo":"task71-trade-bad","Paid":true,"AmountCent":1,"SignatureVerified":true,"TenantID":1,"Extra":1}`),
		"duplicate":    []byte(`{"OrderNo":"` + ord.OrderNo + `","OrderNo":"` + ord.OrderNo + `","Provider":"mock","TradeNo":"task71-trade-bad","Paid":true,"AmountCent":1}`),
		"wrong-amount": task7aCallback(ord.OrderNo, "mock", "task71-trade-bad", ord.AmountCent-1, ord.TenantID, true),
		"wrong-trade":  task7aCallback(ord.OrderNo, "mock", "task71-trade-other", ord.AmountCent, ord.TenantID, true),
		"wrong-tenant": task7aCallback(ord.OrderNo, "mock", "task71-trade-bad", ord.AmountCent, ord.TenantID+1, true),
		"oversize":     append([]byte(`{"OrderNo":"x"}`), make([]byte, 64*1024)...),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			req := base
			req.CallbackRaw = raw
			if _, err := task7aEnqueue(t, s, req); err == nil {
				t.Fatal("invalid callback evidence accepted")
			}
			var n int64
			_ = s.db.Table("mall_provider_refunds").Where("provider_trade_no=?", "task71-trade-bad").Count(&n).Error
			if n != 0 {
				t.Fatalf("invalid callback wrote %d intents", n)
			}
			if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusInvalidated {
				t.Fatalf("invalid callback mutated payment to %d", got)
			}
		})
	}
}

func TestTask7aRejectsWrongReasonAndFlagsOff(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task71-trade-reason", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "task71-trade-reason", ord.AmountCent, ord.TenantID, true)
	req := ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID, PaymentRecordID: pay.ID,
		QuoteVersion: 1, Provider: "mock", TradeNo: "task71-trade-reason", AmountCent: ord.AmountCent,
		Reason: "not_a_reason", CallbackRaw: raw}
	if _, err := task7aEnqueue(t, s, req); err == nil {
		t.Fatal("unknown reason accepted")
	}
	req.Reason = reasonOldQuote
	s.providerRefundEnabled = false
	if _, err := task7aEnqueue(t, s, req); !errors.Is(err, ErrProviderRefundNotReady) {
		t.Fatalf("flags off err=%v", err)
	}
	if err := s.RunProviderRefund(context.Background(), 1, 0); !errors.Is(err, ErrProviderRefundNotReady) {
		t.Fatalf("run flags off err=%v", err)
	}
}

// ---------------------------------------------------------------------------
// Schema validation

func TestTask7aValidateProviderRefundSchemaFreshAndMutations(t *testing.T) {
	s := task7aStore(t)
	if err := s.ValidateProviderRefundSchema(context.Background()); err != nil {
		t.Fatalf("fresh 20-table schema rejected: %v", err)
	}
	for name, mutation := range map[string]string{
		"drop_refund_id":       "ALTER TABLE mall_provider_refunds DROP COLUMN refund_id",
		"drop_uk_provider":     "ALTER TABLE mall_provider_refunds DROP INDEX uk_provider_trade",
		"nonunique_uk":         "ALTER TABLE mall_provider_refunds DROP INDEX uk_refund_id, ADD KEY uk_refund_id (refund_id)",
		"bad_default":          "ALTER TABLE mall_provider_refunds ALTER COLUMN status SET DEFAULT 2",
		"non_ascii_provider":   "ALTER TABLE mall_provider_refunds MODIFY provider VARCHAR(16) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"prefix_index":         "ALTER TABLE mall_provider_refunds DROP INDEX idx_order, ADD KEY idx_order (order_no(10),id)",
		"myisam_mock_ledger":   "ALTER TABLE mall_mock_provider_refunds ENGINE=MyISAM",
		"drop_mock_ledger":     "DROP TABLE mall_mock_provider_refunds",
		"mock_ledger_bad_coll": "ALTER TABLE mall_mock_provider_refunds DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci",
	} {
		t.Run(name, func(t *testing.T) {
			ds := deliveryOrderStore(t)
			ds.providerRefundEnabled, ds.rocketMQTasks = true, true
			if err := ds.db.Exec(mutation).Error; err != nil {
				t.Fatal(err)
			}
			if err := ds.ValidateProviderRefundSchema(context.Background()); err == nil {
				t.Fatalf("mutation %q accepted", name)
			}
		})
	}
}

type stubProviderRefund struct {
	err error
	fn  func(context.Context, string, int64, string) error
}

func (s stubProviderRefund) Refund(ctx context.Context, trade string, amount int64, refundID string) error {
	if s.fn != nil {
		return s.fn(ctx, trade, amount, refundID)
	}
	return s.err
}

var _ = mallerr.CodeInternal
