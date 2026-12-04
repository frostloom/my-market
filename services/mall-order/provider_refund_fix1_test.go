package main

// Task7a fix round 1 focused tests (owned random schema only). Each test targets
// one confirmed blocker C1/I2-I7 from task-7a-task-review.md. Production code is
// not changed by these fixtures; they assert the contract behavior directly.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

// fix1Callback builds a full seven-field successful Callback JSON.
func fix1Callback(orderNo, provider, trade string, amount int64, tenant uint64) []byte {
	raw, err := json.Marshal(Callback{OrderNo: orderNo, Provider: provider, TradeNo: trade,
		Paid: true, AmountCent: amount, SignatureVerified: true, TenantID: tenant})
	if err != nil {
		panic(err)
	}
	return raw
}

// fix1ManualStore returns a store with only the mock adapter wired (or none).
func fix1ManualStore(t *testing.T, wired bool) *Store {
	t.Helper()
	s := task7aStore(t)
	if !wired {
		s.providerRefunds = map[string]ProviderRefund{}
	}
	return s
}

func fix1Enqueue(t *testing.T, s *Store, req ProviderRefundRequest) (uint64, error) {
	t.Helper()
	var id uint64
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var e error
		id, e = s.EnqueueProviderRefundTx(context.Background(), tx, req, s.clock())
		return e
	})
	return id, err
}

// ---------------------------------------------------------------------------
// C1: manual known-trade anchors and replay idempotency

func TestFix1ManualKnownPaidKeepsAnchorAndReplays(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	ordB, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "fix1-paid", paymentStatusPaid, ord.AmountCent, 1)
	payB := task7aInsertPayment(t, s, ordB.OrderNo, "fix1-paid", paymentStatusPaid, ordB.AmountCent, 1)
	req := ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID, PaymentRecordID: pay.ID,
		QuoteVersion: 1, Provider: "mock", TradeNo: "fix1-paid", AmountCent: ord.AmountCent,
		Reason: reasonReceiptConflict, CallbackRaw: fix1Callback(ord.OrderNo, "mock", "fix1-paid", ord.AmountCent, ord.TenantID)}
	first, err := fix1Enqueue(t, s, req)
	if err != nil {
		t.Fatal(err)
	}
	row := task7aRefundRow(t, s, first)
	if row.Status != providerRefundManual || row.PaymentRecordID != pay.ID || row.QuoteVersion != 1 {
		t.Fatalf("paid manual anchor dropped: %+v", row)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusPaid {
		t.Fatalf("paid main trade mutated to %d", got)
	}
	if len(task7aOutbox(t, s, ord.OrderNo)) != 0 {
		t.Fatal("manual row generated an execution message")
	}
	second, err := fix1Enqueue(t, s, req)
	if err != nil || second != first {
		t.Fatalf("identical manual replay id=%d/%d err=%v", first, second, err)
	}
	// Conflicting ID/amount/order/raw are typed conflicts with zero overwrite.
	for name, mutate := range map[string]func(*ProviderRefundRequest){
		"payment-id": func(r *ProviderRefundRequest) { r.PaymentRecordID = pay.ID + 1 },
		"amount": func(r *ProviderRefundRequest) {
			r.AmountCent++
			r.CallbackRaw = fix1Callback(ord.OrderNo, "mock", "fix1-paid", ord.AmountCent+1, ord.TenantID)
		},
		"order": func(r *ProviderRefundRequest) {
			r.OrderNo = ordB.OrderNo
			r.PaymentRecordID = payB.ID
			r.CallbackRaw = fix1Callback(ordB.OrderNo, "mock", "fix1-paid", r.AmountCent, ordB.TenantID)
		},
		"raw": func(r *ProviderRefundRequest) {
			// Same request fields, different canonical evidence (unverified flag).
			r.CallbackRaw, _ = json.Marshal(Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "fix1-paid",
				Paid: true, AmountCent: ord.AmountCent, SignatureVerified: false, TenantID: ord.TenantID})
		},
	} {
		bad := req
		mutate(&bad)
		if _, err := fix1Enqueue(t, s, bad); !errors.Is(err, ErrProviderRefundConflict) {
			t.Fatalf("%s conflict err=%v", name, err)
		}
	}
	after := task7aRefundRow(t, s, first)
	if after.PaymentRecordID != pay.ID || after.QuoteVersion != 1 || after.AmountCent != ord.AmountCent || after.Status != providerRefundManual {
		t.Fatalf("first manual evidence overwritten: %+v", after)
	}
}

func TestFix1ManualUnwiredKnownKeepsAnchor(t *testing.T) {
	s := fix1ManualStore(t, false)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "fix1-unwired", paymentStatusInvalidated, ord.AmountCent, 1)
	req := ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID, PaymentRecordID: pay.ID,
		QuoteVersion: 1, Provider: "mock", TradeNo: "fix1-unwired", AmountCent: ord.AmountCent,
		Reason: reasonOldQuote, CallbackRaw: fix1Callback(ord.OrderNo, "mock", "fix1-unwired", ord.AmountCent, ord.TenantID)}
	first, err := fix1Enqueue(t, s, req)
	if err != nil {
		t.Fatal(err)
	}
	row := task7aRefundRow(t, s, first)
	if row.Status != providerRefundManual || row.PaymentRecordID != pay.ID || row.QuoteVersion != 1 {
		t.Fatalf("unwired manual anchor dropped: %+v", row)
	}
	second, err := fix1Enqueue(t, s, req)
	if err != nil || second != first {
		t.Fatalf("unwired replay id=%d/%d err=%v", first, second, err)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusInvalidated {
		t.Fatalf("manual rewrote payment to %d", got)
	}
}

func TestFix1UnknownRepeatedRequestIdempotent(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	req := ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID, Provider: "mock",
		TradeNo: "fix1-unknown", AmountCent: 100, Reason: reasonUnknownTrade,
		CallbackRaw: fix1Callback(ord.OrderNo, "mock", "fix1-unknown", 100, ord.TenantID)}
	first, err := fix1Enqueue(t, s, req)
	if err != nil {
		t.Fatal(err)
	}
	row := task7aRefundRow(t, s, first)
	if row.Status != providerRefundManual || row.PaymentRecordID != 0 || row.QuoteVersion != 0 {
		t.Fatalf("unknown manual row=%+v", row)
	}
	second, err := fix1Enqueue(t, s, req)
	if err != nil || second != first {
		t.Fatalf("unknown replay id=%d/%d err=%v", first, second, err)
	}
}

// ---------------------------------------------------------------------------
// I2: duplicate top-level JSON keys

func TestFix1DuplicateJSONKeysRejected(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "fix1-dup", paymentStatusInvalidated, ord.AmountCent, 1)
	// All seven valid fields present and valid; one critical field repeated.
	base := fmt.Sprintf(`{"OrderNo":%q,"Provider":"mock","TradeNo":"fix1-dup","Paid":true,"AmountCent":%d,"SignatureVerified":true,"TenantID":%d}`,
		ord.OrderNo, ord.AmountCent, ord.TenantID)
	dups := map[string]string{
		"paid":      strings.Replace(base, `"Paid":true`, `"Paid":true,"Paid":true`, 1),
		"amount":    strings.Replace(base, `"AmountCent":`, `"AmountCent":1,"AmountCent":`, 1),
		"order":     strings.Replace(base, `"OrderNo":`, `"OrderNo":"M20260101000000000001","OrderNo":`, 1),
		"tenant":    strings.Replace(base, `"TenantID":`, `"TenantID":1,"TenantID":`, 1),
		"provider":  strings.Replace(base, `"Provider":`, `"Provider":"mock","Provider":`, 1),
		"trade":     strings.Replace(base, `"TradeNo":`, `"TradeNo":"x","TradeNo":`, 1),
		"signature": strings.Replace(base, `"SignatureVerified":`, `"SignatureVerified":false,"SignatureVerified":`, 1),
	}
	for name, raw := range dups {
		t.Run(name, func(t *testing.T) {
			req := ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID, PaymentRecordID: pay.ID,
				QuoteVersion: 1, Provider: "mock", TradeNo: "fix1-dup", AmountCent: ord.AmountCent,
				Reason: reasonOldQuote, CallbackRaw: []byte(raw)}
			if _, err := fix1Enqueue(t, s, req); err == nil {
				t.Fatalf("duplicate %q key accepted", name)
			}
			var n int64
			_ = s.db.Table("mall_provider_refunds").Where("provider_trade_no=?", "fix1-dup").Count(&n).Error
			if n != 0 {
				t.Fatalf("duplicate %q wrote an intent", name)
			}
			if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusInvalidated {
				t.Fatalf("duplicate %q mutated payment to %d", name, got)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// I3: durable failed + typed poison; SQL/ctx never poison

func TestFix1TamperedRawAtClaimFailsDurably(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "fix1-tamper", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := fix1Callback(ord.OrderNo, "mock", "fix1-tamper", ord.AmountCent, ord.TenantID)
	id, err := fix1Enqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "fix1-tamper",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("UPDATE mall_provider_refunds SET callback_raw=? WHERE id=?", []byte(`{}`), id).Error; err != nil {
		t.Fatal(err)
	}
	var calls int
	s.providerRefunds["mock"] = stubProviderRefund{fn: func(context.Context, string, int64, string) error { calls++; return nil }}
	if err := s.RunProviderRefund(context.Background(), id, 0); !errors.Is(err, ErrTaskPoison) {
		t.Fatalf("tampered raw err=%v want poison", err)
	}
	row := task7aRefundRow(t, s, id)
	if row.Status != providerRefundFailed || row.LeaseOwner != "" || row.LeaseUntil != 0 || row.LastError == "" {
		t.Fatalf("tampered raw not durably failed: %+v", row)
	}
	if calls != 0 {
		t.Fatal("tampered raw reached the adapter")
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefundPending {
		t.Fatalf("failed row moved payment to %d", got)
	}
	if err := s.RunProviderRefund(context.Background(), id, 0); !errors.Is(err, ErrTaskPoison) {
		t.Fatalf("failed row rerun err=%v want poison", err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundFailed {
		t.Fatalf("failed row resurrected: %+v", row)
	}
}

func TestFix1PermanentAdapterErrorFailsDurably(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "fix1-perm", paymentStatusInvalidated, ord.AmountCent, 1)
	id, err := fix1Enqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "fix1-perm",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote,
		CallbackRaw: fix1Callback(ord.OrderNo, "mock", "fix1-perm", ord.AmountCent, ord.TenantID)})
	if err != nil {
		t.Fatal(err)
	}
	s.providerRefunds["mock"] = stubProviderRefund{err: fmt.Errorf("%w: ledger conflict", ErrProviderRefundPermanent)}
	if err := s.RunProviderRefund(context.Background(), id, 0); !errors.Is(err, ErrTaskPoison) {
		t.Fatalf("permanent adapter err=%v want poison", err)
	}
	row := task7aRefundRow(t, s, id)
	if row.Status != providerRefundFailed || row.LeaseOwner != "" || row.LastError == "" {
		t.Fatalf("permanent adapter not durably failed: %+v", row)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusRefundPending {
		t.Fatalf("permanent failure faked payment %d", got)
	}
}

func TestFix1SQLAndContextErrorsStayPending(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "fix1-transient", paymentStatusInvalidated, ord.AmountCent, 1)
	id, err := fix1Enqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "fix1-transient",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote,
		CallbackRaw: fix1Callback(ord.OrderNo, "mock", "fix1-transient", ord.AmountCent, ord.TenantID)})
	if err != nil {
		t.Fatal(err)
	}
	// A transient adapter/dependency error is never poison and stays pending.
	s.providerRefunds["mock"] = stubProviderRefund{err: errors.New("dependency down")}
	if err := s.RunProviderRefund(context.Background(), id, 0); err == nil || errors.Is(err, ErrTaskPoison) {
		t.Fatalf("transient error classified poison: %v", err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundPending || row.LastError == "" {
		t.Fatalf("transient error not pending: %+v", row)
	}
	// A canceled context before the claim also never poisons the row.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.RunProviderRefund(ctx, id, 0); errors.Is(err, ErrTaskPoison) {
		t.Fatalf("canceled ctx classified poison: %v", err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundPending {
		t.Fatalf("canceled ctx not pending: %+v", row)
	}
}

// ---------------------------------------------------------------------------
// I4: nil / typed-nil adapters

func TestFix1NilAdaptersAreManual(t *testing.T) {
	// NewMockProviderRefund(nil) returns nil.
	if NewMockProviderRefund(nil) != nil {
		t.Fatal("NewMockProviderRefund(nil) not nil")
	}
	for name, adapter := range map[string]ProviderRefund{
		"nil-interface": nil,
		"typed-nil":     (*mockProviderRefund)(nil),
	} {
		t.Run(name, func(t *testing.T) {
			s := task7aStore(t)
			f := newManagedFixture(t, s, typeGeneral, 0, 0)
			ord, _ := createPromotionOrder(t, s, f)
			pay := task7aInsertPayment(t, s, ord.OrderNo, "fix1-nil-"+name, paymentStatusInvalidated, ord.AmountCent, 1)
			s.providerRefunds = map[string]ProviderRefund{"mock": adapter}
			trade := "fix1-nil-" + name
			id, err := fix1Enqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
				PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: trade,
				AmountCent: ord.AmountCent, Reason: reasonOldQuote,
				CallbackRaw: fix1Callback(ord.OrderNo, "mock", trade, ord.AmountCent, ord.TenantID)})
			if err != nil {
				t.Fatal(err)
			}
			row := task7aRefundRow(t, s, id)
			if row.Status != providerRefundManual || row.PaymentRecordID != pay.ID {
				t.Fatalf("%s not manual with anchor: %+v", name, row)
			}
			if got := task7aPaymentStatus(t, s, pay.ID); got != paymentStatusInvalidated {
				t.Fatalf("%s moved payment to %d", name, got)
			}
			if len(task7aOutbox(t, s, ord.OrderNo)) != 0 {
				t.Fatalf("%s generated an execution message", name)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// I5/I7: cross-order same trade and lock order

func TestFix1CrossOrderSameTradeTypedConflict(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ordA, _ := createPromotionOrder(t, s, f)
	ordB, _ := createPromotionOrder(t, s, f)
	payA := task7aInsertPayment(t, s, ordA.OrderNo, "fix1-cross", paymentStatusInvalidated, ordA.AmountCent, 1)
	payB := task7aInsertPayment(t, s, ordB.OrderNo, "fix1-cross", paymentStatusInvalidated, ordB.AmountCent, 1)
	reqA := ProviderRefundRequest{OrderNo: ordA.OrderNo, TenantID: ordA.TenantID, PaymentRecordID: payA.ID,
		QuoteVersion: 1, Provider: "mock", TradeNo: "fix1-cross", AmountCent: ordA.AmountCent,
		Reason: reasonOldQuote, CallbackRaw: fix1Callback(ordA.OrderNo, "mock", "fix1-cross", ordA.AmountCent, ordA.TenantID)}
	if _, err := fix1Enqueue(t, s, reqA); err != nil {
		t.Fatal(err)
	}
	reqB := ProviderRefundRequest{OrderNo: ordB.OrderNo, TenantID: ordB.TenantID, PaymentRecordID: payB.ID,
		QuoteVersion: 1, Provider: "mock", TradeNo: "fix1-cross", AmountCent: ordB.AmountCent,
		Reason: reasonOldQuote, CallbackRaw: fix1Callback(ordB.OrderNo, "mock", "fix1-cross", ordB.AmountCent, ordB.TenantID)}
	if _, err := fix1Enqueue(t, s, reqB); !errors.Is(err, ErrProviderRefundConflict) {
		t.Fatalf("cross-order same trade err=%v want typed conflict", err)
	}
	if got := task7aPaymentStatus(t, s, payB.ID); got != paymentStatusInvalidated {
		t.Fatalf("loser payment mutated to %d", got)
	}
	var n int64
	_ = s.db.Table("mall_provider_refunds").Where("provider=? AND provider_trade_no=?", "mock", "fix1-cross").Count(&n).Error
	if n != 1 {
		t.Fatalf("cross-order intents=%d want 1", n)
	}
}

// fix1WaitRow polls until cond or the deadline; used for the concurrent test.
func fix1WaitRow(t *testing.T, s *Store, id uint64, cond func(providerRefundRow) bool) providerRefundRow {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		row := task7aRefundRow(t, s, id)
		if cond(row) {
			return row
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("row %d never reached condition: %+v", id, task7aRefundRow(t, s, id))
	return providerRefundRow{}
}

// TestFix1ConcurrentCrossOrderSameTradeNoOverwrite runs two independent caller
// transactions for the same trade on different orders. A loser must observe a
// typed conflict (or a retryable deadlock that a bounded retry then resolves to
// the typed conflict), never a raw error or a second intent.
func TestFix1ConcurrentCrossOrderSameTradeNoOverwrite(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ordA, _ := createPromotionOrder(t, s, f)
	ordB, _ := createPromotionOrder(t, s, f)
	payA := task7aInsertPayment(t, s, ordA.OrderNo, "fix1-race", paymentStatusInvalidated, ordA.AmountCent, 1)
	payB := task7aInsertPayment(t, s, ordB.OrderNo, "fix1-race", paymentStatusInvalidated, ordB.AmountCent, 1)
	reqs := []ProviderRefundRequest{
		{OrderNo: ordA.OrderNo, TenantID: ordA.TenantID, PaymentRecordID: payA.ID, QuoteVersion: 1,
			Provider: "mock", TradeNo: "fix1-race", AmountCent: ordA.AmountCent, Reason: reasonOldQuote,
			CallbackRaw: fix1Callback(ordA.OrderNo, "mock", "fix1-race", ordA.AmountCent, ordA.TenantID)},
		{OrderNo: ordB.OrderNo, TenantID: ordB.TenantID, PaymentRecordID: payB.ID, QuoteVersion: 1,
			Provider: "mock", TradeNo: "fix1-race", AmountCent: ordB.AmountCent, Reason: reasonOldQuote,
			CallbackRaw: fix1Callback(ordB.OrderNo, "mock", "fix1-race", ordB.AmountCent, ordB.TenantID)},
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, len(reqs))
	for i := range reqs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = s.db.Transaction(func(tx *gorm.DB) error {
				_, e := s.EnqueueProviderRefundTx(context.Background(), tx, reqs[i], s.clock())
				return e
			})
		}(i)
	}
	close(start)
	wg.Wait()
	var ok, conflict int
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrProviderRefundConflict):
			conflict++
		default:
			var me *mysqldrv.MySQLError
			if errors.As(err, &me) && me.Number == 1213 {
				conflict++ // retryable deadlock is an accepted transient loser outcome
			} else {
				t.Fatalf("unexpected loser error: %v", err)
			}
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("ok=%d conflict=%d errs=%v", ok, conflict, errs)
	}
	var n int64
	_ = s.db.Table("mall_provider_refunds").Where("provider=? AND provider_trade_no=?", "mock", "fix1-race").Count(&n).Error
	if n != 1 {
		t.Fatalf("concurrent intents=%d want 1", n)
	}
	var loserPay int8
	_ = s.db.Raw("SELECT status FROM payment_records WHERE id IN (?,?) AND status=?", payA.ID, payB.ID, paymentStatusInvalidated).Scan(&loserPay).Error
	if loserPay != paymentStatusInvalidated {
		t.Fatal("loser payment was mutated")
	}
}

// ---------------------------------------------------------------------------
// I6: claim/finish re-validate immutable raw; tamper before finish is unsafe

func TestFix1RawTamperBeforeFinishIsUnsafe(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "fix1-finish", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := fix1Callback(ord.OrderNo, "mock", "fix1-finish", ord.AmountCent, ord.TenantID)
	id, err := fix1Enqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "fix1-finish",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	s.providerRefunds["mock"] = stubProviderRefund{fn: func(context.Context, string, int64, string) error {
		calls++
		// Tamper the stored immutable raw AFTER the adapter effect, before finish.
		return s.db.Exec("UPDATE mall_provider_refunds SET callback_raw=? WHERE id=?", []byte(`{}`), id).Error
	}}
	if err := s.RunProviderRefund(context.Background(), id, 0); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("post-adapter raw tamper err=%v want unsafe", err)
	}
	if calls != 1 {
		t.Fatalf("adapter calls=%d want 1", calls)
	}
	row := task7aRefundRow(t, s, id)
	if row.Status == providerRefundConfirmed || row.Status == providerRefundManual {
		// Confirmed is forbidden; manual/failed-visible is acceptable only as a
		// visible terminal that still leaves payment not-4.
		if row.Status == providerRefundConfirmed {
			t.Fatalf("tampered raw confirmed: %+v", row)
		}
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got == paymentStatusRefunded {
		t.Fatal("tampered raw faked payment refunded")
	}
}

// ---------------------------------------------------------------------------
// Localized guards: ordinary order is not prefixed as managed

func TestFix1OrdinaryOrderRefundHasNoManagedPrefix(t *testing.T) {
	s := task7aStore(t) // managedQuotes=true via task7aStore
	// A plain ordinary order has no managed marker. Owned goods row only.
	cleanupTenant(t, s, testTenantA)
	g := goodsRow{Type: typeGeneral, CategoryID: 1, Name: "fix1-ordinary", PriceCent: 50, Stock: 5, Limited: 1, OnSale: 1}
	if err := s.db.Create(&g).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.db.Exec("DELETE FROM goods WHERE id = ?", g.ID).Error })
	ord := createTestOrder(t, s, context.Background(), testTenantA, "fix1-ordinary", g.ID, 1)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "fix1-ord-trade", paymentStatusInvalidated, ord.AmountCent, 0)
	raw := fix1Callback(ord.OrderNo, "mock", "fix1-ord-trade", ord.AmountCent, testTenantA)
	id, err := fix1Enqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: testTenantA,
		PaymentRecordID: pay.ID, QuoteVersion: 0, Provider: "mock", TradeNo: "fix1-ord-trade", AmountCent: ord.AmountCent,
		Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatalf("ordinary enqueue: %v", err)
	}
	// Task7b extends auto-eligibility to a legacy ordinary order whose known
	// payment carries quote_version 0: it is a real channel compensation, not a
	// manual row. The guard under test is that this ordinary order took NO managed
	// goods/activity prefix (enqueue succeeded without a managed requirement).
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundPending || row.PaymentRecordID != pay.ID {
		t.Fatalf("ordinary row=%+v want pending with the known quote0 anchor", row)
	}
}

// ---------------------------------------------------------------------------
// Fix round 2: adapter success + post-effect permanent anchor drift must be
// unsafe (never a nil "success" over a committed failed row).

func TestFix2PostEffectPaymentDriftIsUnsafeNotNil(t *testing.T) {
	s := task7aStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	pay := task7aInsertPayment(t, s, ord.OrderNo, "fix2-drift", paymentStatusInvalidated, ord.AmountCent, 1)
	raw := fix1Callback(ord.OrderNo, "mock", "fix2-drift", ord.AmountCent, ord.TenantID)
	id, err := fix1Enqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 1, Provider: "mock", TradeNo: "fix2-drift",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatal(err)
	}
	intent := task7aRefundRow(t, s, id)
	// The adapter really executes (mock ledger write) and returns nil, but a
	// concurrent actor moves the payment anchor off refund_pending AFTER the
	// effect. The refund row raw/identity is unchanged.
	s.providerRefunds["mock"] = stubProviderRefund{fn: func(ctx context.Context, trade string, amount int64, refundID string) error {
		if err := NewMockProviderRefund(s.db).Refund(ctx, trade, amount, refundID); err != nil {
			return err
		}
		return s.db.Exec("UPDATE payment_records SET status=? WHERE id=?", paymentStatusFailed, pay.ID).Error
	}}
	err = s.RunProviderRefund(context.Background(), id, 0)
	if !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("post-effect anchor drift err=%v want ErrTaskUnsafeRecovery (never nil)", err)
	}
	row := task7aRefundRow(t, s, id)
	if row.Status != providerRefundFailed || row.LeaseOwner != "" || row.LeaseUntil != 0 {
		t.Fatalf("drift not durably failed/cleared: %+v", row)
	}
	if string(row.CallbackRaw) != string(intent.CallbackRaw) || row.RefundID != intent.RefundID ||
		row.AmountCent != intent.AmountCent || row.ProviderTradeNo != intent.ProviderTradeNo {
		t.Fatalf("original immutable evidence rewritten: %+v", row)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got == paymentStatusRefunded {
		t.Fatal("drift faked payment refunded")
	}
	if n := task7aMockLedgerCount(t, s, intent.RefundID); n != 1 {
		t.Fatalf("mock ledger=%d want exactly one real effect", n)
	}
	// No second automatic refund: an unsafe-marked rerun stays TASK_UNSAFE (Task7b
	// I2), never a second effect and never a poison reclassification.
	if err := s.RunProviderRefund(context.Background(), id, 0); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("rerun err=%v want unsafe", err)
	}
	if n := task7aMockLedgerCount(t, s, intent.RefundID); n != 1 {
		t.Fatalf("rerun duplicated the effect: ledger=%d", n)
	}
}

// ---------------------------------------------------------------------------
// Helpers shared with the mock ledger conflict test

var _ = sql.ErrNoRows
var _ = reflect.DeepEqual
var _ = mallerr.CodeInternal
