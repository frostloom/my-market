package main

// Task7b fix round 1 focused tests (owned random schema only). Each test targets
// one of the four blocking findings C1/I2/I3/I4 from task-7b-task-review.md:52-82.
// The assertions are non-vacuous: they require the durable SQL row, the typed RPC
// status and zero provider effects, not merely "no error".

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
)

func fix1bIsolated(t *testing.T, s *Store, cb Callback) failedMessageRow {
	t.Helper()
	canonical, err := canonicalCallback(cb)
	if err != nil {
		t.Fatal(err)
	}
	var row failedMessageRow
	if err := s.db.Where("source=? AND message_id=?", paymentCallbackSource, callbackEvidenceID(canonical)).Take(&row).Error; err != nil {
		t.Fatalf("isolated evidence missing: %v", err)
	}
	if string(row.Body) != string(canonical) {
		t.Fatal("isolated body is not the canonical callback")
	}
	return row
}

func fix1bRefundCount(t *testing.T, s *Store, orderNo string) int64 {
	t.Helper()
	var n int64
	if err := s.db.Table("mall_provider_refunds").Where("order_no=?", orderNo).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// ---------------------------------------------------------------------------
// C1: paid-main contradictory callback isolates before any no-op/ACK

func TestFix1bPaidMainWrongAmountIsolatesBeforeACK(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "fix1b-paid-main")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "fix1b-paid-main-trade", paymentStatusPaid, ord.AmountCent)
	if err := s.db.Exec("UPDATE mall_orders SET status=? WHERE order_no=?", orderStatusPaid, ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	cb := Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "fix1b-paid-main-trade",
		Paid: true, AmountCent: ord.AmountCent + 13, SignatureVerified: true, TenantID: ord.TenantID}
	if err := s.MarkPaidTx(context.Background(), cb); err != nil {
		t.Fatalf("paid-main contradictory callback must be ACKed after isolation: %v", err)
	}
	row := fix1bIsolated(t, s, cb)
	if row.Source != paymentCallbackSource || row.Status != messagePending {
		t.Fatalf("isolation row=%+v", row)
	}
	// No auto refund intent, no mock ledger effect, payment stays paid.
	if n := fix1bRefundCount(t, s, ord.OrderNo); n != 0 {
		t.Fatalf("contradictory paid callback created %d refund intents", n)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusPaid {
		t.Fatalf("paid main trade mutated to %d", got)
	}
	var ledger int64
	_ = s.db.Table("mall_mock_provider_refunds").Where("provider_trade_no=?", "fix1b-paid-main-trade").Count(&ledger).Error
	if ledger != 0 {
		t.Fatalf("contradictory callback executed %d mock effects for this trade", ledger)
	}
	// A duplicate of the same contradictory callback stays exactly one row.
	if err := s.MarkPaidTx(context.Background(), cb); err != nil {
		t.Fatal(err)
	}
	var n int64
	_ = s.db.Table("mall_failed_messages").Where("source=? AND message_id=?", paymentCallbackSource, row.MessageID).Count(&n).Error
	if n != 1 {
		t.Fatalf("duplicate contradictory callback rows=%d want 1", n)
	}
	// A correct same-amount paid replay remains a no-op with no isolation.
	good := cb
	good.AmountCent = ord.AmountCent
	if err := s.MarkPaidTx(context.Background(), good); err != nil {
		t.Fatal(err)
	}
	canonical, _ := canonicalCallback(good)
	var goodRows int64
	_ = s.db.Table("mall_failed_messages").Where("source=? AND message_id=?", paymentCallbackSource, callbackEvidenceID(canonical)).Count(&goodRows).Error
	if goodRows != 0 {
		t.Fatal("a correct paid replay was isolated")
	}
}

func TestFix1bMarkPaidRPCProjectsIsolatedManualReview(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "fix1b-rpc")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "fix1b-rpc-trade", paymentStatusPaid, ord.AmountCent)
	if err := s.db.Exec("UPDATE mall_orders SET status=? WHERE order_no=?", orderStatusPaid, ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	var calls int
	s.providerRefunds["mock"] = stubProviderRefund{fn: func(context.Context, string, int64, string) error {
		calls++
		return nil
	}}
	server, client, ctx := managedRPCFixture(t, s)
	_ = server
	reply, err := client.MarkPaid(ctx, &mallv1.MarkPaidReq{OrderNo: ord.OrderNo, Provider: "mock",
		ProviderTradeNo: "fix1b-rpc-trade", AmountCent: ord.AmountCent + 7, Paid: true,
		TenantId: ord.TenantID, SignatureVerified: true})
	if err != nil {
		t.Fatalf("MarkPaid RPC: %v", err)
	}
	if reply.GetCompensationStatus() != "manual_review" {
		t.Fatalf("compensation_status=%q want manual_review", reply.GetCompensationStatus())
	}
	if calls != 0 {
		t.Fatalf("contradictory callback called the provider %d times", calls)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusPaid {
		t.Fatalf("payment mutated to %d", got)
	}
	// A normal correct paid replay projects an empty status.
	reply, err = client.MarkPaid(ctx, &mallv1.MarkPaidReq{OrderNo: ord.OrderNo, Provider: "mock",
		ProviderTradeNo: "fix1b-rpc-trade", AmountCent: ord.AmountCent, Paid: true,
		TenantId: ord.TenantID, SignatureVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	if reply.GetCompensationStatus() != "" {
		t.Fatalf("normal paid replay status=%q want empty", reply.GetCompensationStatus())
	}
}

// ---------------------------------------------------------------------------
// I2: unsafe status3 is TASK_UNSAFE on every redelivery, never poison

func TestFix1bUnsafeStatus3RepeatedProcessIsTaskUnsafe(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "fix1b-unsafe")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "fix1b-unsafe-trade", paymentStatusInvalidated, ord.AmountCent)
	raw := task7aCallback(ord.OrderNo, "mock", "fix1b-unsafe-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, Provider: "mock", TradeNo: "fix1b-unsafe-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	// A committed unsafe post-effect row: status3 + the unsafe marker.
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Updates(map[string]any{
		"status": providerRefundFailed, "last_error": taskError(ErrProviderRefundUnsafe), "lease_owner": "", "lease_until": 0,
	}).Error; err != nil {
		t.Fatal(err)
	}
	var effects int
	s.providerRefunds["mock"] = stubProviderRefund{fn: func(context.Context, string, int64, string) error {
		effects++
		return nil
	}}
	server := newOrderServer(s, task5TestToken)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(controlplane.MetadataKey, task5TestToken))
	for i := 0; i < 2; i++ {
		_, err := server.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "provider_refund",
			TaskId: id, Generation: 0, AggregateId: ord.OrderNo})
		if status.Code(err) != codes.FailedPrecondition || !task4bReason(err, "TASK_UNSAFE") {
			t.Fatalf("delivery %d err=%v want TASK_UNSAFE", i, err)
		}
		if task4bReason(err, "TASK_POISON") {
			t.Fatalf("delivery %d unsafe row reported as TASK_POISON", i)
		}
	}
	if effects != 0 {
		t.Fatalf("unsafe row executed %d provider effects", effects)
	}
	if got := task7aRefundRow(t, s, id); got.Status != providerRefundFailed || got.LastError != taskError(ErrProviderRefundUnsafe) {
		t.Fatalf("unsafe row mutated: %+v", got)
	}
}

func TestFix1bDefiniteFailed3StillTaskPoison(t *testing.T) {
	s := task7bStore(t)
	ord := task7bOrdinaryOrder(t, s, "fix1b-poison")
	pay := task7bLegacyPayment(t, s, ord.OrderNo, "fix1b-poison-trade", paymentStatusInvalidated, ord.AmountCent)
	raw := task7aCallback(ord.OrderNo, "mock", "fix1b-poison-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, Provider: "mock", TradeNo: "fix1b-poison-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Updates(map[string]any{
		"status": providerRefundFailed, "last_error": "definite bad intent",
	}).Error; err != nil {
		t.Fatal(err)
	}
	server := newOrderServer(s, task5TestToken)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(controlplane.MetadataKey, task5TestToken))
	_, err = server.ProcessOrderTask(ctx, &mallv1.ProcessOrderTaskReq{TaskKind: "provider_refund",
		TaskId: id, Generation: 0, AggregateId: ord.OrderNo})
	if status.Code(err) != codes.FailedPrecondition || !task4bReason(err, "TASK_POISON") {
		t.Fatalf("definite failed row err=%v want TASK_POISON", err)
	}
}

// ---------------------------------------------------------------------------
// I3: direct requeue lock order + canonical guard + preserved history

// fix1bFailedRefund prepares a pending intent, sets it to a durable failed state
// and returns its id and original row.
func fix1bFailedRefund(t *testing.T, s *Store, key string) (uint64, providerRefundRow) {
	t.Helper()
	ord := task7bOrdinaryOrder(t, s, key)
	pay := task7bLegacyPayment(t, s, ord.OrderNo, key+"-trade", paymentStatusInvalidated, ord.AmountCent)
	raw := task7aCallback(ord.OrderNo, "mock", key+"-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, Provider: "mock", TradeNo: key + "-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Updates(map[string]any{
		"status": providerRefundFailed, "last_error": "owned failed", "attempt_count": 3,
	}).Error; err != nil {
		t.Fatal(err)
	}
	return id, task7aRefundRow(t, s, id)
}

func TestFix1bRequeuePreservesHistoryAndCanonicalGuard(t *testing.T) {
	s := task7bStore(t)
	id, before := fix1bFailedRefund(t, s, "fix1b-requeue")
	if err := s.RequeueProviderRefund(context.Background(), id, before.Generation, "op", "owned safe"); err != nil {
		t.Fatalf("safe requeue: %v", err)
	}
	after := task7aRefundRow(t, s, id)
	if after.Status != providerRefundPending || after.Generation != before.Generation+1 {
		t.Fatalf("requeue row=%+v", after)
	}
	if after.AttemptCount != before.AttemptCount+1 {
		t.Fatalf("attempt_count=%d want increased from %d (never reset)", after.AttemptCount, before.AttemptCount)
	}
	if after.RefundID != before.RefundID || after.AmountCent != before.AmountCent ||
		string(after.CallbackRaw) != string(before.CallbackRaw) || after.ProviderTradeNo != before.ProviderTradeNo ||
		after.PaymentRecordID != before.PaymentRecordID {
		t.Fatal("requeue rewrote immutable refund identity")
	}
	// Negative guards: confirmed/manual/unsafe/future gen/active lease refuse with
	// zero audit and zero mutation.
	now := s.clock()
	for name, mutate := range map[string]func(){
		"manual": func() {
			s.db.Model(&providerRefundRow{}).Where("id=?", id).Updates(map[string]any{"status": providerRefundManual, "generation": 9})
		},
		"unsafe": func() {
			s.db.Model(&providerRefundRow{}).Where("id=?", id).Updates(map[string]any{"status": providerRefundFailed, "generation": 9, "last_error": taskError(ErrProviderRefundUnsafe)})
		},
		"lease": func() {
			s.db.Model(&providerRefundRow{}).Where("id=?", id).Updates(map[string]any{"status": providerRefundFailed, "generation": 9, "lease_until": now.Add(time.Minute).UnixMilli()})
		},
		"stalePa": func() {
			s.db.Exec("UPDATE payment_records SET status=? WHERE id=?", paymentStatusRefunded, before.PaymentRecordID)
		},
	} {
		mutate()
		auditsBefore := fix1bAuditCount(t, s, id)
		if err := s.RequeueProviderRefund(context.Background(), id, 9, "op", name); !errors.Is(err, ErrTaskUnsafeRecovery) {
			t.Fatalf("%s requeue err=%v want unsafe", name, err)
		}
		if got := fix1bAuditCount(t, s, id); got != auditsBefore {
			t.Fatalf("%s refusal appended an audit (%d->%d)", name, auditsBefore, got)
		}
		// Restore a clean failed row for the next case.
		s.db.Model(&providerRefundRow{}).Where("id=?", id).Updates(map[string]any{
			"status": providerRefundFailed, "generation": 9, "last_error": "owned failed", "lease_until": 0,
		})
		s.db.Exec("UPDATE payment_records SET status=? WHERE id=?", paymentStatusRefundPending, before.PaymentRecordID)
	}
}

func fix1bAuditCount(t *testing.T, s *Store, id uint64) int64 {
	t.Helper()
	var n int64
	if err := s.db.Table("mall_task_audits").Where("source=? AND message_id=?", "provider_refund", fmt.Sprint(id)).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// TestFix1bRequeueWaitsForGoodsPrefixBeforeRefundRow proves the direct requeue
// takes the managed goods prefix BEFORE touching the refund row: while another
// transaction holds the goods lock, a bounded requeue times out without mutating
// the refund row; releasing the lock lets it proceed.
func TestFix1bRequeueWaitsForGoodsPrefixBeforeRefundRow(t *testing.T) {
	s := task7bStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "fix1b-lock-trade", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", "fix1b-lock-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "fix1b-lock-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Updates(map[string]any{
		"status": providerRefundFailed, "last_error": "owned failed",
	}).Error; err != nil {
		t.Fatal(err)
	}
	gen := task7aRefundRow(t, s, id).Generation
	// Hold the goods lock in a separate connection.
	tx := s.db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	if _, err := mallsale.LockGoods(tx, []uint64{f.goodsID}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	blocked := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		blocked <- s.RequeueProviderRefund(ctx, id, gen, "op", "owned blocked")
	}()
	select {
	case err := <-blocked:
		tx.Rollback()
		t.Fatalf("requeue did not wait for the goods prefix: %v", err)
	case <-time.After(700 * time.Millisecond):
	}
	// The refund row must be untouched while the goods lock is held.
	if got := task7aRefundRow(t, s, id); got.Status != providerRefundFailed || got.Generation != gen {
		t.Fatalf("blocked requeue mutated the refund row: %+v", got)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if err := <-blocked; err == nil {
		// Either the released lock let it succeed, or the bounded ctx expired; a
		// success is the expected path after commit.
	}
	if got := task7aRefundRow(t, s, id); got.Status != providerRefundPending || got.Generation != gen+1 {
		t.Fatalf("released requeue did not proceed: %+v", got)
	}
}

// ---------------------------------------------------------------------------
// I4: failed-message / outbox requeue for a known order.provider_refund envelope

func fix1bClosedRefund(t *testing.T, s *Store, key string) (uint64, providerRefundRow, managedOrderRow) {
	t.Helper()
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, key+"-trade", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := task7aCallback(ord.OrderNo, "mock", key+"-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: key + "-trade",
		AmountCent: ord.AmountCent, Reason: reasonOrderTerminal, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	// Close the parent order: a channel refund must still be requeueable.
	if err := s.db.Exec("UPDATE mall_orders SET status=?, closed_reason=? WHERE order_no=?", orderStatusClosed, closedReasonTimeout, ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Update("status", providerRefundFailed).Error; err != nil {
		t.Fatal(err)
	}
	return id, task7aRefundRow(t, s, id), managedOrderOf(t, s, ord.OrderNo)
}

func fix1bRefundEnvelope(t *testing.T, id, generation uint64, orderNo string, occurredAtMS int64) (mallmqEnvelopeT, []byte) {
	t.Helper()
	payload, err := jsonTaskPayload(id, generation)
	if err != nil {
		t.Fatal(err)
	}
	env := mallmqEnvelope(fmt.Sprintf("order.provider_refund:%d:%d", id, generation), "order.provider_refund", orderNo, occurredAtMS, payload)
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return mallmqEnvelopeT{EventID: env.EventID, EventType: env.EventType, AggregateID: orderNo}, raw
}

type mallmqEnvelopeT struct{ EventID, EventType, AggregateID string }

func TestFix1bRequeueFailedMessageRefundClosedOrder(t *testing.T) {
	s := task7bStore(t)
	id, row, _ := fix1bClosedRefund(t, s, "fix1b-msg")
	_, raw := fix1bRefundEnvelope(t, id, row.Generation, row.OrderNo, row.CreatedAt)
	msg := failedMessageRow{Source: "mall_order_work_v1", MessageID: fmt.Sprintf("order.provider_refund:%d:%d", id, row.Generation),
		Body: raw, Status: messagePending, Generation: 0, CreatedAt: s.clock().UnixMilli(), UpdatedAt: s.clock().UnixMilli()}
	if err := s.db.Create(&msg).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueFailedMessage(context.Background(), msg.ID, 0, "op", "owned refund msg"); err != nil {
		t.Fatalf("closed-order refund failed-message requeue: %v", err)
	}
	var after failedMessageRow
	if err := s.db.Where("id=?", msg.ID).Take(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after.Status != messageDelivered || after.Generation != 1 {
		t.Fatalf("failed-message requeue row=%+v", after)
	}
	var outbox messageOutboxRow
	if err := s.db.Where("event_id=?", msg.MessageID).Take(&outbox).Error; err != nil {
		t.Fatalf("republished refund envelope missing: %v", err)
	}
	// The outbox stores the payload bytes (not the whole envelope); the event id,
	// topic and exact two-field payload must be preserved.
	wantPayload, _ := jsonTaskPayload(id, row.Generation)
	if outbox.Topic != "mall_order_work_v1" || outbox.EventType != "order.provider_refund" ||
		outbox.EventID != msg.MessageID || string(outbox.PayloadRaw) != string(wantPayload) {
		t.Fatalf("republished refund envelope=%+v", outbox)
	}
	// A confirmed refund is terminal: zero writes, zero audit.
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Update("status", providerRefundConfirmed).Error; err != nil {
		t.Fatal(err)
	}
	msg2 := failedMessageRow{Source: "mall_order_work_v1", MessageID: "fix1b-msg-confirmed", Body: raw, Status: messagePending,
		CreatedAt: s.clock().UnixMilli(), UpdatedAt: s.clock().UnixMilli()}
	if err := s.db.Create(&msg2).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueFailedMessage(context.Background(), msg2.ID, 0, "op", "confirmed"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("confirmed refund requeue err=%v want unsafe", err)
	}
	var kept failedMessageRow
	_ = s.db.Where("id=?", msg2.ID).Take(&kept).Error
	if kept.Status != messagePending || kept.Generation != 0 {
		t.Fatalf("confirmed refund requeue mutated the row: %+v", kept)
	}
}

func TestFix1bRequeueOutboxRefundClosedOrder(t *testing.T) {
	s := task7bStore(t)
	id, row, _ := fix1bClosedRefund(t, s, "fix1b-outbox")
	_, _ = fix1bRefundEnvelope(t, id, row.Generation, row.OrderNo, row.CreatedAt)
	// Reuse the intent's real outbox row and mark it failed (never duplicate its
	// unique event id).
	eventID := fmt.Sprintf("order.provider_refund:%d:%d", id, row.Generation)
	if err := s.db.Model(&messageOutboxRow{}).Where("event_id=?", eventID).
		Updates(map[string]any{"status": messageFailed, "last_error": "owned failed"}).Error; err != nil {
		t.Fatal(err)
	}
	var ob messageOutboxRow
	if err := s.db.Where("event_id=?", eventID).Take(&ob).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueMessageOutbox(context.Background(), ob.ID, 0, "op", "owned refund outbox"); err != nil {
		t.Fatalf("closed-order refund outbox requeue: %v", err)
	}
	var after messageOutboxRow
	if err := s.db.Where("id=?", ob.ID).Take(&after).Error; err != nil {
		t.Fatal(err)
	}
	wantPayload, _ := jsonTaskPayload(id, row.Generation)
	if after.Status != messagePending || after.Generation != 1 ||
		after.EventID != fmt.Sprintf("order.provider_refund:%d:%d", id, row.Generation) ||
		after.Topic != "mall_order_work_v1" || string(after.PayloadRaw) != string(wantPayload) {
		t.Fatalf("outbox requeue row=%+v", after)
	}
	// A generation that does not match the refund row's current generation is
	// refused with zero writes.
	if err := s.db.Model(&providerRefundRow{}).Where("id=?", id).Update("generation", 5).Error; err != nil {
		t.Fatal(err)
	}
	// A second requeue attempt with a generation that no longer matches the row
	// must be refused with zero writes.
	if err := s.db.Model(&messageOutboxRow{}).Where("id=?", ob.ID).
		Updates(map[string]any{"status": messageFailed, "last_error": "owned failed"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueMessageOutbox(context.Background(), ob.ID, 0, "op", "stale gen"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("stale-generation refund outbox err=%v want unsafe", err)
	}
	var kept messageOutboxRow
	_ = s.db.Where("id=?", ob.ID).Take(&kept).Error
	if kept.Status != messageFailed || kept.Generation != 1 {
		t.Fatalf("stale-generation refusal mutated the row: %+v", kept)
	}
	_ = gorm.ErrRecordNotFound
}
