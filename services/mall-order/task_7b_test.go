package main

// Task7b focused tests: callback routing, worker/runtime integration and
// recovery for the durable channel-refund core built by Task7a. Every fixture
// runs only in an explicitly owned random schema; no live market row or real
// payment is touched.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
)

// task7bStore is the runtime-shaped store: refunds on, mock adapter wired.
func task7bStore(t *testing.T) *Store {
	t.Helper()
	s := task7aStore(t)
	s.managedQuotes = true
	return s
}

// task7bOrdinaryOrder creates a plain (kind2) order with no managed marker.
func task7bOrdinaryOrder(t *testing.T, s *Store, key string) *Order {
	t.Helper()
	g := goodsRow{Type: typeGeneral, CategoryID: 1, Name: "task7b-owned", PriceCent: 6900, OrigPriceCent: 6900, Stock: 5, Limited: 1, OnSale: 1}
	if err := s.db.Create(&g).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.db.Exec("DELETE FROM goods WHERE id=?", g.ID).Error })
	ord := createTestOrder(t, s, context.Background(), testTenantA, key, g.ID, 1)
	t.Cleanup(func() {
		for _, q := range []string{
			"DELETE FROM mall_provider_refunds WHERE order_no=?", "DELETE FROM mall_mock_provider_refunds WHERE refund_id IN (SELECT refund_id FROM mall_provider_refunds WHERE order_no=?)",
			"DELETE FROM payment_records WHERE order_no=?", "DELETE FROM fulfillment_tasks WHERE order_no=?",
			"DELETE FROM mall_order_items WHERE order_no=?", "DELETE FROM mall_orders WHERE order_no=?",
			"DELETE FROM mall_failed_messages WHERE message_id LIKE ?",
		} {
			_ = s.db.Exec(q, ord.OrderNo).Error
		}
	})
	return ord
}

// task7bResetRefunds clears any refund intent/ledger rows left by earlier tests
// in the same owned schema, so a bounded recovery/list scan sees only this test's
// rows (the schema is disposable and owned by this run).
func task7bResetRefunds(t *testing.T, s *Store) {
	t.Helper()
	for _, q := range []string{"DELETE FROM mall_provider_refunds", "DELETE FROM mall_mock_provider_refunds"} {
		if err := s.db.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
}

// task7bLegacyPayment inserts a known ordinary payment row with quote_version 0.
func task7bLegacyPayment(t *testing.T, s *Store, orderNo, trade string, status int8, amount int64) managedPaymentRow {
	t.Helper()
	rec := managedPaymentRow{OrderNo: orderNo, Provider: "mock", ProviderTradeNo: trade,
		Status: status, AmountCent: amount, QuoteVersion: 0}
	if err := s.db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	return rec
}

// ---------------------------------------------------------------------------
// 3) Ordinary known quote0 auto eligibility (the 7a core change)

func TestTask7bOrdinaryKnownQuote0IsAutoEligible(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "task7b-quote0")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-quote0-trade", paymentStatusInvalidated, ord.AmountCent)
	raw := task7aCallback(ord.OrderNo, "mock", "task7b-quote0-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 0, Provider: "mock", TradeNo: "task7b-quote0-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatalf("ordinary quote0 enqueue: %v", err)
	}
	row := task7aRefundRow(t, s, id)
	if row.Status != providerRefundPending || row.PaymentRecordID != pay.ID || row.QuoteVersion != 0 {
		t.Fatalf("ordinary quote0 row=%+v want pending with the known anchor", row)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefundPending {
		t.Fatalf("payment status=%d want 6", got)
	}
	// The real adapter executes and confirms; payment becomes refunded.
	if err := s.RunProviderRefund(context.Background(), id, 0); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := task7aRefundRow(t, s, id).Status; got != providerRefundConfirmed {
		t.Fatalf("intent status=%d want 2", got)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefunded {
		t.Fatalf("payment status=%d want 4", got)
	}
}

func TestTask7bManagedQuote0StaysManual(t *testing.T) {
	s := task7bStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	// A managed marker with quote version 0 must never be inferred as legacy.
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task7b-mq0", paymentStatusInvalidated, ord.AmountCent, 0)
	raw := task7aCallback(ord.OrderNo, "mock", "task7b-mq0", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 0, Provider: "mock", TradeNo: "task7b-mq0",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatalf("managed quote0 enqueue: %v", err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundManual || row.PaymentRecordID != pay.ID {
		t.Fatalf("managed quote0 row=%+v want manual with anchor", row)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusInvalidated {
		t.Fatalf("managed quote0 payment mutated to %d", got)
	}
}

// ---------------------------------------------------------------------------
// 2) Callback routing through MarkPaidTx

func TestTask7bMarkPaidOrdinaryOldQuoteCompensates(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "task7b-cb-old")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-cb-old-trade", paymentStatusInvalidated, ord.AmountCent)
	cb := Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "task7b-cb-old-trade",
		Paid: true, AmountCent: ord.AmountCent, SignatureVerified: true, TenantID: ord.TenantID}
	if err := s.MarkPaidTx(context.Background(), cb); err != nil {
		t.Fatalf("mark paid: %v", err)
	}
	var intent providerRefundRow
	if err := s.db.Where("order_no=? AND provider_trade_no=?", ord.OrderNo, "task7b-cb-old-trade").Take(&intent).Error; err != nil {
		t.Fatalf("no compensation intent: %v", err)
	}
	if intent.Status != providerRefundPending || intent.PaymentRecordID != pay.ID {
		t.Fatalf("intent=%+v", intent)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefundPending {
		t.Fatalf("payment status=%d want 6 (never fake refunded)", got)
	}
	if row := managedOrderOf(t, s, ord.OrderNo); row.Status != orderStatusCreated {
		t.Fatalf("order mutated: %+v", row)
	}
}

func TestTask7bMarkPaidCurrentTradeStillPays(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "task7b-cb-current")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-cb-current-trade", paymentStatusCreated, ord.AmountCent)
	cb := Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "task7b-cb-current-trade",
		Paid: true, AmountCent: ord.AmountCent, SignatureVerified: true, TenantID: ord.TenantID}
	if err := s.MarkPaidTx(context.Background(), cb); err != nil {
		t.Fatalf("mark paid: %v", err)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusPaid {
		t.Fatalf("payment status=%d want paid", got)
	}
	var n int64
	_ = s.db.Table("mall_provider_refunds").Where("order_no=?", ord.OrderNo).Count(&n).Error
	if n != 0 {
		t.Fatal("current valid trade created a compensation intent")
	}
}

func TestTask7bMarkPaidUnknownTradeIsManual(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "task7b-cb-unknown")
	cb := Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "task7b-cb-unknown-trade",
		Paid: true, AmountCent: ord.AmountCent, SignatureVerified: true, TenantID: ord.TenantID}
	if err := s.MarkPaidTx(context.Background(), cb); err != nil {
		t.Fatalf("mark paid: %v", err)
	}
	var intent providerRefundRow
	if err := s.db.Where("order_no=? AND provider_trade_no=?", ord.OrderNo, "task7b-cb-unknown-trade").Take(&intent).Error; err != nil {
		t.Fatalf("unknown trade not retained for manual review: %v", err)
	}
	if intent.Status != providerRefundManual || intent.PaymentRecordID != 0 {
		t.Fatalf("unknown trade intent=%+v", intent)
	}
	var paid int64
	_ = s.db.Table("payment_records").Where("order_no=? AND status=?", ord.OrderNo, paymentStatusPaid).Count(&paid).Error
	if paid != 0 {
		t.Fatal("unknown trade fabricated a paid payment row")
	}
}

func TestTask7bMarkPaidUnknownOrderIsNotFoundZeroWrite(t *testing.T) {
	s := task7bStore(t)
	cb := Callback{OrderNo: "M202612010000000000001", Provider: "mock", TradeNo: "task7b-orphan",
		Paid: true, AmountCent: 100, SignatureVerified: true, TenantID: testTenantA}
	err := s.MarkPaidTx(context.Background(), cb)
	var me *mallerr.Error
	if !errors.As(err, &me) || me.Code != mallerr.CodeOrderNotFound {
		t.Fatalf("unknown order err=%v want MALL_30001", err)
	}
	var orders, intents int64
	_ = s.db.Table("mall_orders").Where("order_no=?", cb.OrderNo).Count(&orders).Error
	_ = s.db.Table("mall_provider_refunds").Where("order_no=?", cb.OrderNo).Count(&intents).Error
	if orders != 0 || intents != 0 {
		t.Fatalf("unknown order wrote orders=%d intents=%d", orders, intents)
	}
}

func TestTask7bMarkPaidContradictoryEvidenceIsDurablyIsolated(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "task7b-cb-conflict")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-cb-conflict-trade", paymentStatusInvalidated, ord.AmountCent)
	first := Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "task7b-cb-conflict-trade",
		Paid: true, AmountCent: ord.AmountCent, SignatureVerified: true, TenantID: ord.TenantID}
	if err := s.MarkPaidTx(context.Background(), first); err != nil {
		t.Fatalf("first callback: %v", err)
	}
	var intent providerRefundRow
	if err := s.db.Where("order_no=? AND provider_trade_no=?", ord.OrderNo, "task7b-cb-conflict-trade").Take(&intent).Error; err != nil {
		t.Fatal(err)
	}
	// A different charged amount for the same provider/trade is contradictory.
	second := first
	second.AmountCent = ord.AmountCent - 5
	if err := s.MarkPaidTx(context.Background(), second); err != nil {
		t.Fatalf("contradictory callback must be ACKed after durable isolation, got %v", err)
	}
	after := task7aRefundRow(t, s, intent.ID)
	if after.AmountCent != intent.AmountCent || string(after.CallbackRaw) != string(intent.CallbackRaw) || after.Status != intent.Status {
		t.Fatalf("first evidence overwritten: %+v", after)
	}
	// The contradictory receipt is durably visible in mall_failed_messages with
	// the canonical callback sha as message_id and the pinned source.
	canonical, _ := canonicalCallback(second)
	wantID := callbackEvidenceID(canonical)
	var isolated failedMessageRow
	if err := s.db.Where("source=? AND message_id=?", paymentCallbackSource, wantID).Take(&isolated).Error; err != nil {
		t.Fatalf("contradictory receipt not isolated: %v", err)
	}
	if string(isolated.Body) != string(canonical) {
		t.Fatal("isolated body is not the canonical callback")
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefundPending {
		t.Fatalf("conflict mutated payment to %d", got)
	}
}

func TestTask7bMarkPaidPaidMainTradeWrongAmountIsManualNotAutoRefund(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "task7b-cb-maintrade")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-cb-maintrade", paymentStatusPaid, ord.AmountCent)
	// The order is already paid (main trade); a different-amount replay of the
	// same trade must not auto-refund the whole transaction.
	if err := s.db.Exec("UPDATE mall_orders SET status=? WHERE order_no=?", orderStatusPaid, ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	cb := Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "task7b-cb-maintrade",
		Paid: true, AmountCent: ord.AmountCent + 11, SignatureVerified: true, TenantID: ord.TenantID}
	if err := s.MarkPaidTx(context.Background(), cb); err != nil {
		t.Fatalf("paid main trade replay: %v", err)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusPaid {
		t.Fatalf("paid main trade mutated to %d", got)
	}
	var row providerRefundRow
	err := s.db.Where("order_no=? AND provider_trade_no=?", ord.OrderNo, "task7b-cb-maintrade").Take(&row).Error
	if err == nil && row.Status != providerRefundManual {
		t.Fatalf("paid main trade auto refunded: %+v", row)
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------------------
// 1) Runtime gate ORDER_PROVIDER_REFUNDS

func TestTask7bParseProviderRefundsFlag(t *testing.T) {
	for value, want := range map[string]bool{"": false, "off": false, "on": true} {
		got, err := parseProviderRefundsFlag(value)
		if err != nil || got != want {
			t.Fatalf("parse(%q)=(%v,%v) want (%v,nil)", value, got, err, want)
		}
	}
	for _, bad := range []string{"true", "1", "ON", "yes", " on"} {
		if _, err := parseProviderRefundsFlag(bad); err == nil {
			t.Fatalf("parse(%q) accepted an illegal value", bad)
		}
	}
}

func TestTask7bInitializeProviderRefundsStartup(t *testing.T) {
	s := ownedManagedStore(t)
	s.managedQuotes = true
	ctx := context.Background()
	// On requires rocketmq transport, the complete 20-table schema and the mock
	// adapter under the exact key.
	if err := s.initializeProviderRefunds(ctx, true, "legacy"); err == nil {
		t.Fatal("on without rocketmq transport accepted")
	}
	if s.providerRefundEnabled {
		t.Fatal("rejected on left the switch enabled")
	}
	if err := s.initializeProviderRefunds(ctx, true, "rocketmq"); err != nil {
		t.Fatalf("on with rocketmq+complete schema rejected: %v", err)
	}
	if !s.providerRefundEnabled || s.wiredAdapter("mock") == nil {
		t.Fatal("on did not enable the core and wire the mock adapter")
	}
	if s.wiredAdapter("stripe") != nil {
		t.Fatal("on wired a non-mock provider")
	}
}

func TestTask7bInitializeProviderRefundsOffWithIntentsFails(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "task7b-off-intent")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-off-trade", paymentStatusInvalidated, ord.AmountCent)
	raw := task7aCallback(ord.OrderNo, "mock", "task7b-off-trade", ord.AmountCent, ord.TenantID, true)
	if _, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, Provider: "mock", TradeNo: "task7b-off-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw}); err != nil {
		t.Fatal(err)
	}
	off := &Store{db: s.db}
	off.managedQuotes = true
	if err := off.initializeProviderRefunds(context.Background(), false, "rocketmq"); err == nil {
		t.Fatal("off with existing refund intent started silently")
	}
	if off.providerRefundEnabled {
		t.Fatal("off enabled the core")
	}
}

func TestTask7bStoreEntryRejectsWhenFlagOff(t *testing.T) {
	s := ownedManagedStore(t)
	s.managedQuotes = true // providerRefundEnabled stays false
	ord := task7bOrdinaryOrder(t, s, "task7b-store-off")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-store-off-trade", paymentStatusInvalidated, ord.AmountCent)
	raw := task7aCallback(ord.OrderNo, "mock", "task7b-store-off-trade", ord.AmountCent, ord.TenantID, true)
	_, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, Provider: "mock", TradeNo: "task7b-store-off-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if !errors.Is(err, ErrProviderRefundNotReady) {
		t.Fatalf("store entry with flag off err=%v want ErrProviderRefundNotReady", err)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusInvalidated {
		t.Fatalf("flag-off store entry mutated payment to %d", got)
	}
}

// ---------------------------------------------------------------------------
// 4) Worker/server dispatch

func TestTask7bProcessOrderTaskProviderRefund(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "task7b-rpc")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-rpc-trade", paymentStatusInvalidated, ord.AmountCent)
	raw := task7aCallback(ord.OrderNo, "mock", "task7b-rpc-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, Provider: "mock", TradeNo: "task7b-rpc-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	server := newOrderServer(s, task5TestToken)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(controlplane.MetadataKey, task5TestToken))
	// A wrong aggregate is a durable anchor mismatch with zero effects.
	_, err = server.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "provider_refund", TaskId: id, Generation: 0, AggregateId: "M202612010000000000009"})
	if status.Code(err) != codes.FailedPrecondition || !task4bReason(err, "TASK_ENVELOPE_MISMATCH") {
		t.Fatalf("wrong aggregate err=%v want TASK_ENVELOPE_MISMATCH", err)
	}
	if got := task7aRefundRow(t, s, id).Generation; got != 0 {
		t.Fatalf("wrong aggregate claimed the row: generation=%d", got)
	}
	if n := task7aMockLedgerCount(t, s, task7aRefundRow(t, s, id).RefundID); n != 0 {
		t.Fatal("wrong aggregate executed a refund effect")
	}
	reply, err := server.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "provider_refund", TaskId: id, Generation: 0, AggregateId: ord.OrderNo})
	if err != nil || reply == nil {
		t.Fatalf("provider_refund RPC reply=%v err=%v", reply, err)
	}
	if got := task7aRefundRow(t, s, id).Status; got != providerRefundConfirmed {
		t.Fatalf("intent status=%d want confirmed", got)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefunded {
		t.Fatalf("payment status=%d want refunded", got)
	}
}

func TestTask7bProcessOrderTaskManualIsUnsafeNotPoison(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "task7b-rpc-manual")
	raw := task7aCallback(ord.OrderNo, "mock", "task7b-rpc-manual-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		Provider: "mock", TradeNo: "task7b-rpc-manual-trade", AmountCent: ord.AmountCent,
		Reason: reasonUnknownTrade, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	server := newOrderServer(s, task5TestToken)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(controlplane.MetadataKey, task5TestToken))
	_, err = server.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "provider_refund", TaskId: id, Generation: 0, AggregateId: ord.OrderNo})
	if status.Code(err) != codes.FailedPrecondition || !task4bReason(err, "TASK_UNSAFE") {
		t.Fatalf("manual refund err=%v want TASK_UNSAFE (never poison)", err)
	}
	if task4bReason(err, "TASK_POISON") {
		t.Fatal("manual row reported as poison")
	}
	if got := task7aRefundRow(t, s, id).Status; got != providerRefundManual {
		t.Fatalf("manual row mutated to %d", got)
	}
}

// ---------------------------------------------------------------------------
// 5) Recovery cursor

func TestTask7bRunDueOrderTasksRecoversRefund(t *testing.T) {
	s := task7bStore(t)
	task7bResetRefunds(t, s)
	ord := task7bOrdinaryOrder(t, s, "task7b-recover")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-recover-trade", paymentStatusInvalidated, ord.AmountCent)
	raw := task7aCallback(ord.OrderNo, "mock", "task7b-recover-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, Provider: "mock", TradeNo: "task7b-recover-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the outbox message having been ACKed without the intent running:
	// the recovery cursor must still drive the current generation.
	if err := s.db.Model(&messageOutboxRow{}).Where("event_type='order.provider_refund' AND aggregate_id=?", ord.OrderNo).Update("status", messageDelivered).Error; err != nil {
		t.Fatal(err)
	}
	now := s.clock()
	if err := s.RunDueOrderTasks(context.Background(), now, 10); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if got := task7aRefundRow(t, s, id).Status; got != providerRefundConfirmed {
		t.Fatalf("recovery did not run the refund: status=%d", got)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefunded {
		t.Fatalf("recovery payment status=%d", got)
	}
	// Manual and failed rows are never auto-requeued by the cursor.
	manualOrder := task7bOrdinaryOrder(t, s, "task7b-recover-manual")
	manualRaw := task7aCallback(manualOrder.OrderNo, "mock", "task7b-recover-manual-trade", manualOrder.AmountCent, manualOrder.TenantID, true)
	manualID, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: manualOrder.OrderNo, TenantID: manualOrder.TenantID,
		Provider: "mock", TradeNo: "task7b-recover-manual-trade", AmountCent: manualOrder.AmountCent,
		Reason: reasonUnknownTrade, CallbackRaw: manualRaw})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RunDueOrderTasks(context.Background(), now, 10); err != nil {
		t.Fatalf("recovery replay: %v", err)
	}
	if got := task7aRefundRow(t, s, manualID).Status; got != providerRefundManual {
		t.Fatalf("recovery auto-ran a manual refund: status=%d", got)
	}
}

// ---------------------------------------------------------------------------
// 5) Failed list and safe requeue

func TestTask7bListFailedRefundExposesRawAndError(t *testing.T) {
	s := task7bStore(t)
	task7bResetRefunds(t, s)
	ord := task7bOrdinaryOrder(t, s, "task7b-list")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-list-trade", paymentStatusInvalidated, ord.AmountCent)
	raw := task7aCallback(ord.OrderNo, "mock", "task7b-list-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, Provider: "mock", TradeNo: "task7b-list-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Updates(map[string]any{"status": providerRefundFailed, "last_error": "owned failed"}).Error; err != nil {
		t.Fatal(err)
	}
	rows, err := s.listFailedTasksKind(context.Background(), "provider_refund", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.TaskID == id {
			found = true
			if r.LastError != "owned failed" || string(r.OriginalPayload) != string(task7aRefundRow(t, s, id).CallbackRaw) {
				t.Fatalf("failed view=%+v", r)
			}
		}
	}
	if !found {
		t.Fatal("failed provider_refund row not listed")
	}
}

func TestTask7bRequeueFailedRefundGuardsAndBumpsGeneration(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "task7b-requeue")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "task7b-requeue-trade", paymentStatusInvalidated, ord.AmountCent)
	raw := task7aCallback(ord.OrderNo, "mock", "task7b-requeue-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, Provider: "mock", TradeNo: "task7b-requeue-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// A pending row is not requeueable.
	if err := s.RequeueProviderRefund(ctx, id, 0, "op", "not failed"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("pending requeue err=%v want unsafe", err)
	}
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Updates(map[string]any{"status": providerRefundFailed, "last_error": "owned failed"}).Error; err != nil {
		t.Fatal(err)
	}
	first := task7aRefundRow(t, s, id)
	// An unsafe marker must never be requeued automatically or by an operator.
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Update("last_error", taskError(ErrProviderRefundUnsafe)).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueProviderRefund(ctx, id, 0, "op", "unsafe"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("unsafe requeue err=%v", err)
	}
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Update("last_error", "owned failed").Error; err != nil {
		t.Fatal(err)
	}
	// Wrong expected generation is rejected.
	if err := s.RequeueProviderRefund(ctx, id, 7, "op", "wrong gen"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("wrong generation err=%v", err)
	}
	if err := s.RequeueProviderRefund(ctx, id, 0, "op", "owned safe requeue"); err != nil {
		t.Fatalf("safe requeue: %v", err)
	}
	after := task7aRefundRow(t, s, id)
	if after.Status != providerRefundPending || after.Generation != first.Generation+1 {
		t.Fatalf("requeue row=%+v", after)
	}
	if after.RefundID != first.RefundID || after.AmountCent != first.AmountCent || string(after.CallbackRaw) != string(first.CallbackRaw) ||
		after.ProviderTradeNo != first.ProviderTradeNo || after.PaymentRecordID != first.PaymentRecordID {
		t.Fatal("requeue rewrote immutable refund identity")
	}
	var audits int64
	_ = s.db.Table("mall_task_audits").Where("source=? AND message_id=?", "provider_refund", fmt.Sprint(id)).Count(&audits).Error
	if audits != 1 {
		t.Fatalf("requeue audits=%d want 1", audits)
	}
}

var _ = json.Marshal
var _ = time.Now
var _ = grpc.WithTransportCredentials
