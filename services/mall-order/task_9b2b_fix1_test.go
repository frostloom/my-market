package main

// Task9b2b fix round 1 focused tests (order). These are REAL behaviour tests
// written BEFORE the production fix; they exercise the nine review findings and
// must fail against the current implementation.
//
// Every fixture runs only in the explicitly owned random schema and writes only
// its own rows. No live market/private stack row or real payment is touched.

import (
	"context"
	crand "crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// I1: mid-normalization legacy fallback must be blocked, not continued.

// commitNormalizedOrigin writes the committed output of a successful
// normalization (origin3 + quote v1 + order current version/amount) directly on the
// Store's own connection (autocommit). It never touches goods, so it does not
// contend with a concurrent prefix lock.
func commitNormalizedOrigin(t *testing.T, s *Store, f *legacyNormalizeFixture, now time.Time) {
	t.Helper()
	var orderID uint64
	var created time.Time
	if err := s.db.Raw("SELECT id,created_at FROM mall_orders WHERE order_no=?", f.voucher).Row().Scan(&orderID, &created); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec(`INSERT INTO mall_order_origins (order_no,event_id,tenant_id,activity_id,allocation_id,goods_id,promotion_version,policy_version,accepted_at_ms,start_at_ms,end_at_ms,ordinary_price_cent,seckill_price_cent,face_value_cent,bonus_cent,item_type,created_at_ms)
		VALUES (?,?,?,?,0,?,?,3,?,?,?,?,?,0,0,1,?)`,
		f.voucher, "legacy.normalized:"+f.voucher, f.tenant, f.activityID, f.goodsID, f.cutoverID,
		created.UnixMilli(), f.start.UnixMilli(), f.end.UnixMilli(), f.ordinaryPrice, f.oldPrice, now.UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("INSERT INTO mall_order_quotes (order_no,quote_version,price_phase,amount_cent,discount_deadline_ms,payment_deadline_ms,repriced_at_ms,created_at_ms) VALUES (?,1,'promotion',?,?,?,?,?)",
		f.voucher, f.oldPrice, f.D, f.D+quotePaymentWindow.Milliseconds(), now.UnixMilli(), now.UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("UPDATE mall_orders SET current_quote_version=1 WHERE order_no=?", f.voucher).Error; err != nil {
		t.Fatal(err)
	}
}

// TestTask9b2bFix1GateBlocksLegacyFallbackAfterConcurrentNormalization proves that
// when a normalization commits between the unlocked probe and the legacy body, the
// legacy BeginPayment/MarkPaid/Expire observe the committed origin under the held
// order lock and return the retryable migration sentinel with ZERO trade/payment/
// close effects.
func TestTask9b2bFix1GateBlocksLegacyFallbackAfterConcurrentNormalization(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"begin", "markpaid", "expire"} {
		t.Run(kind, func(t *testing.T) {
			s := normalizeStore(t)
			f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
			s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
			// Commit the "concurrent" normalization the first time the legacy body
			// touches `goods` (the first prefix lock). At that instant the unlocked
			// probe has already seen "legacy" and the order lock is NOT yet held, so
			// the external write on the Store connection cannot deadlock.
			var once sync.Once
			cb := fmt.Sprintf("task9b2b-fix1-i1-%s", kind)
			if err := s.db.Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
				if tx.Statement.Table != "goods" {
					return
				}
				once.Do(func() { commitNormalizedOrigin(t, s, f, time.UnixMilli(f.D-time.Minute.Milliseconds())) })
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.db.Callback().Query().Remove(cb) })

			var err error
			switch kind {
			case "begin":
				_, _, _, err = s.BeginPaymentAtQuote(ctx, f.tenant, f.voucher, "mock", f.oldPrice, 0)
			case "markpaid":
				err = s.MarkPaidTx(ctx, Callback{OrderNo: f.voucher, Provider: "mock", TradeNo: "task9b2b-fix1-i1",
					Paid: true, AmountCent: f.oldPrice, TenantID: f.tenant})
			case "expire":
				ageSeckillOrder(t, s, f.voucher, 16*time.Minute)
				_, _, _, err = s.ExpireSeckillOrder(ctx, f.voucher)
			}
			if !errors.Is(err, ErrLegacyMigrationPending) {
				t.Fatalf("%s after concurrent normalization err=%v, want migration pending", kind, err)
			}
			var me *mallerr.Error
			if !errors.As(err, &me) || me.Code != mallerr.CodeUpstreamUnavailable || !me.Retryable {
				t.Fatalf("%s not typed retryable MALL_50003: %v", kind, err)
			}
			// Zero legacy effects: no trade, no paid row, no close.
			if n := countRows(t, s, "payment_records", f.voucher); n != 0 {
				t.Fatalf("%s wrote %d payment rows", kind, n)
			}
			var status int8
			if err := s.db.Raw("SELECT status FROM mall_orders WHERE order_no=?", f.voucher).Scan(&status).Error; err != nil {
				t.Fatal(err)
			}
			if status != orderStatusCreated {
				t.Fatalf("%s changed order status to %d", kind, status)
			}
		})
	}
}

// TestTask9b2bFix1GateLiftsOnlyAfterControlledCore proves the sentinel is a
// routing hint: the SAME order then succeeds through the controlled core.
func TestTask9b2bFix1GateLiftsOnlyAfterControlledCore(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
		t.Fatal(err)
	}
	trade, _, q, err := s.BeginPaymentAtQuote(context.Background(), f.tenant, f.voucher, "mock", f.oldPrice, 1)
	if err != nil || trade == "" || q == nil || q.Version != 1 {
		t.Fatalf("controlled begin after normalization trade=%q q=%+v err=%v", trade, q, err)
	}
}

// ---------------------------------------------------------------------------
// I4: physical old layout must keep legacy kind3 behaviour (no new-table query).

// TestTask9b2bFix1OldPhysicalLayoutKeepsLegacyKind3 provisions its OWN random
// schema (the package schema is shared), drops the quote tables and additive
// columns, then proves Begin/MarkPaid/Expire for a positive legacy kind3 order still
// work without querying the missing tables.
func TestTask9b2bFix1OldPhysicalLayoutKeepsLegacyKind3(t *testing.T) {
	ctx := context.Background()
	old := openDedicatedOldLayoutStore(t)
	g := goodsRow{Type: typeGeneral, CategoryID: 1, Name: "task9b2b-fix1-old", Stock: 17, Limited: 1, OnSale: 1}
	if err := old.db.Create(&g).Error; err != nil {
		t.Fatal(err)
	}
	v := ownedSeckillVoucher(t, old)
	if _, err := old.CreateSeckillOrder(ctx, seckillTestTenant, v, g.ID, 123, 0, 0, typeGeneral); err != nil {
		t.Fatal(err)
	}
	// BeginPayment (legacy) must allocate a trade without touching quote tables.
	trade, reused, err := old.BeginPaymentTx(ctx, seckillTestTenant, v, "mock", 123)
	if err != nil || reused || trade == "" {
		t.Fatalf("old-layout begin trade=%q reused=%t err=%v", trade, reused, err)
	}
	// MarkPaid (legacy) must settle without quote tables.
	if err := old.MarkPaidTx(ctx, Callback{OrderNo: v, Provider: "mock", TradeNo: trade, Paid: true, AmountCent: 123, TenantID: seckillTestTenant}); err != nil {
		t.Fatalf("old-layout markpaid: %v", err)
	}
	// Expire on a fresh created order keeps the 15-minute rule.
	v2 := ownedSeckillVoucher(t, old)
	if _, err := old.CreateSeckillOrder(ctx, seckillTestTenant, v2, g.ID, 123, 0, 0, typeGeneral); err != nil {
		t.Fatal(err)
	}
	ageSeckillOrder(t, old, v2, 16*time.Minute)
	expired, status, reason, err := old.ExpireSeckillOrder(ctx, v2)
	if err != nil || !expired || status != "closed" || reason != "timeout" {
		t.Fatalf("old-layout expire=(%v,%s,%q,%v)", expired, status, reason, err)
	}
}

// openDedicatedOldLayoutStore provisions a private random schema from
// docs/spec/db-schema.sql, drops the quote tables + additive columns, and returns a
// Store bound to it. It never touches the package's shared schema.
func openDedicatedOldLayoutStore(t *testing.T) *Store {
	t.Helper()
	admin := os.Getenv("SECKILL_TEST_MYSQL_DSN")
	if strings.TrimSpace(admin) == "" {
		t.Skip("SECKILL_TEST_MYSQL_DSN not set: dedicated old-layout fixture disabled")
	}
	cfg, err := mysqldrv.ParseDSN(admin)
	if err != nil {
		t.Fatalf("admin DSN: %v", err)
	}
	var suffix [16]byte
	if _, err := crand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "market_rmq_order_" + hex.EncodeToString(suffix[:])
	ddl, err := os.ReadFile("../../docs/spec/db-schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	text := string(ddl)
	for _, ident := range []string{"CREATE DATABASE IF NOT EXISTS `market`", "USE `market`"} {
		text = strings.Replace(text, ident, strings.Replace(ident, "`market`", "`"+name+"`", 1), 1)
	}
	// Apply the full DDL via the admin (empty DB) connection.
	adminCfg := *cfg
	adminCfg.DBName = ""
	adminCfg.MultiStatements = true
	adminDB, err := sql.Open("mysql", adminCfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = adminDB.Exec("DROP DATABASE IF EXISTS `" + name + "`")
		_ = adminDB.Close()
	})
	if _, err := adminDB.Exec(text); err != nil {
		t.Fatalf("bootstrap dedicated schema: %v", err)
	}
	// Drop the quote capability on THIS schema only.
	for _, ddl := range []string{
		"DROP TABLE IF EXISTS mall_order_quotes",
		"DROP TABLE IF EXISTS mall_order_origins",
		"ALTER TABLE mall_orders DROP COLUMN current_quote_version",
		"ALTER TABLE payment_records DROP COLUMN quote_version",
	} {
		if _, err := adminDB.Exec(ddl); err != nil {
			t.Fatalf("old-layout DDL %q: %v", ddl, err)
		}
	}
	// Seed the goods anchor rows the tests reference (113 etc.) into the dedicated
	// schema by copying from the shared one.
	storeCfg := *cfg
	storeCfg.DBName = name
	storeCfg.ParseTime = true
	s, err := OpenStore(storeCfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// ---------------------------------------------------------------------------
// I2: zero-version refund guard binds the old trade to the migration instant.

func TestTask9b2bFix1OldTradeRefundAutoEligibleAcrossRealCreationGap(t *testing.T) {
	s := normalizeRefundStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// Migration happens at D, well AFTER the order was created (D-30min) and after
	// a realistic payment row created a few seconds after the order.
	s.now = func() time.Time { return time.UnixMilli(f.D) }
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
		t.Fatal(err)
	}
	orderCreated := time.UnixMilli(f.D - 30*time.Minute.Milliseconds())
	payCreated := orderCreated.Add(5 * time.Second) // after order create, before migration
	rec := managedPaymentRow{OrderNo: f.voucher, Provider: "mock", ProviderTradeNo: "task9b2b-fix1-i2",
		Status: paymentStatusInvalidated, AmountCent: f.oldPrice, QuoteVersion: 0, CreatedAt: payCreated, UpdatedAt: payCreated}
	if err := s.db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	raw := task7aCallback(f.voucher, "mock", "task9b2b-fix1-i2", f.oldPrice, f.tenant, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: f.voucher, TenantID: f.tenant,
		PaymentRecordID: rec.ID, QuoteVersion: 0, Provider: "mock", TradeNo: "task9b2b-fix1-i2",
		AmountCent: f.oldPrice, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// Real old trade must be auto-eligible (pending 6), not manual.
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundPending {
		t.Fatalf("old-trade refund status=%d want pending(1) manual=%d", row.Status, providerRefundManual)
	}
	if got := task7aPaymentStatus(t, s, rec.ID); got != paymentStatusRefundPending {
		t.Fatalf("payment status=%d want 6", got)
	}
	// Real adapter call completes: payment 4, ledger written, original preserved.
	if err := s.RunProviderRefund(context.Background(), id, 0); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := task7aPaymentStatus(t, s, rec.ID); got != paymentStatusRefunded {
		t.Fatalf("payment status=%d want 4", got)
	}
	if n := task7aMockLedgerCount(t, s, stableRefundID("mock", "task9b2b-fix1-i2")); n != 1 {
		t.Fatalf("mock ledger rows=%d", n)
	}
	var after managedPaymentRow
	if err := s.db.Where("id=?", rec.ID).Take(&after).Error; err != nil || after.QuoteVersion != 0 || after.AmountCent != f.oldPrice {
		t.Fatalf("original payment rewritten: %+v err=%v", after, err)
	}
}

// TestTask9b2bFix1PaymentCreatedAfterMigrationStaysManual proves a payment row
// created AFTER the migration instant is never auto-refunded on the zero-version
// exception.
func TestTask9b2bFix1PaymentCreatedAfterMigrationStaysManual(t *testing.T) {
	s := normalizeRefundStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	s.now = func() time.Time { return time.UnixMilli(f.D) }
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
		t.Fatal(err)
	}
	late := time.UnixMilli(f.D + time.Minute.Milliseconds())
	rec := managedPaymentRow{OrderNo: f.voucher, Provider: "mock", ProviderTradeNo: "task9b2b-fix1-i2-late",
		Status: paymentStatusInvalidated, AmountCent: f.oldPrice, QuoteVersion: 0, CreatedAt: late, UpdatedAt: late}
	if err := s.db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	raw := task7aCallback(f.voucher, "mock", "task9b2b-fix1-i2-late", f.oldPrice, f.tenant, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: f.voucher, TenantID: f.tenant,
		PaymentRecordID: rec.ID, QuoteVersion: 0, Provider: "mock", TradeNo: "task9b2b-fix1-i2-late",
		AmountCent: f.oldPrice, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundManual {
		t.Fatalf("post-migration payment auto-eligible: status=%d", row.Status)
	}
}

// ---------------------------------------------------------------------------
// I3: normalization readiness requires the refund core + full layouts.

func TestTask9b2bFix1NormalizeRequiresRefundReadiness(t *testing.T) {
	// A store with managed quotes + rocketmq but the refund core OFF: the normalizer
	// must refuse with the typed retryable MALL_50003 and zero writes.
	s := ownedManagedStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	if s.providerRefundEnabled {
		t.Fatal("fixture must start with the refund core off")
	}
	_, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
	if err == nil {
		t.Fatal("normalization ran with the refund core off")
	}
	var me *mallerr.Error
	if !errors.As(err, &me) || me.Code != mallerr.CodeUpstreamUnavailable || !me.Retryable {
		t.Fatalf("not-ready must be typed retryable MALL_50003, got %v", err)
	}
	// Zero writes.
	if countNormalizedOrigins(t, s, f.voucher) != 0 || quoteRowCount(t, s, f.voucher) != 0 {
		t.Fatal("not-ready normalization wrote origin/quote")
	}
	var status int8
	if err := s.db.Raw("SELECT status FROM mall_orders WHERE order_no=?", f.voucher).Scan(&status).Error; err != nil || status != orderStatusCreated {
		t.Fatalf("not-ready normalization changed status=%d err=%v", status, err)
	}
}

// ---------------------------------------------------------------------------
// I8: legacy intent decoder accepts the complete optional metadata triple.

func TestTask9b2bFix1IntentDecoderAcceptsCompletePolicy1Triple(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// Rewrite the intent as a real 12-field policy1 diagnostic raw (the exact shape
	// json.Marshal produces for a versioned legacy event).
	payload := map[string]any{
		"voucher": f.voucher, "activity_id": f.activityID, "tenant_id": f.tenant, "goods_id": f.goodsID,
		"price_cent": f.oldPrice, "face_cent": 0, "bonus_cent": 0, "item_type": 1,
		"created_ms": time.Now().Add(-40 * time.Minute).UnixMilli(),
		"event_id":   "seckill.reservation:" + f.voucher, "transport_version": 2, "policy_version": 1,
	}
	raw, _ := json.Marshal(payload)
	if n := len(raw); n == 0 {
		t.Fatal("marshal")
	}
	if err := s.db.Exec("UPDATE seckill_outbox SET payload=? WHERE voucher_no=? AND kind=1", string(raw), f.voucher).Error; err != nil {
		t.Fatal(err)
	}
	// Keep created_ms consistent with the ticket so the I9 window check passes.
	var ticketCreated time.Time
	if err := s.db.Raw("SELECT created_at FROM seckill_orders WHERE voucher_no=?", f.voucher).Scan(&ticketCreated).Error; err != nil {
		t.Fatal(err)
	}
	payload["created_ms"] = ticketCreated.UnixMilli()
	raw, _ = json.Marshal(payload)
	if err := s.db.Exec("UPDATE seckill_outbox SET payload=? WHERE voucher_no=? AND kind=1", string(raw), f.voucher).Error; err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
		t.Fatalf("12-field policy1 intent rejected: %v", err)
	}
	if countNormalizedOrigins(t, s, f.voucher) != 1 {
		t.Fatal("12-field policy1 intent did not normalize")
	}
}

func TestTask9b2bFix1IntentDecoderRejectsBadMetadataTuples(t *testing.T) {
	for name, mutate := range map[string]func(m map[string]any){
		"partial-triple":    func(m map[string]any) { delete(m, "policy_version") },
		"unknown-transport": func(m map[string]any) { m["transport_version"] = 7 },
		"policy2":           func(m map[string]any) { m["policy_version"] = 2 },
		"extra-unknown":     func(m map[string]any) { m["ordinary_price_cent"] = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			s := normalizeStore(t)
			f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
			var ticketCreated time.Time
			if err := s.db.Raw("SELECT created_at FROM seckill_orders WHERE voucher_no=?", f.voucher).Scan(&ticketCreated).Error; err != nil {
				t.Fatal(err)
			}
			m := map[string]any{
				"voucher": f.voucher, "activity_id": f.activityID, "tenant_id": f.tenant, "goods_id": f.goodsID,
				"price_cent": f.oldPrice, "face_cent": 0, "bonus_cent": 0, "item_type": 1,
				"created_ms": ticketCreated.UnixMilli(),
				"event_id":   "seckill.reservation:" + f.voucher, "transport_version": 2, "policy_version": 1,
			}
			mutate(m)
			raw, _ := json.Marshal(m)
			if err := s.db.Exec("UPDATE seckill_outbox SET payload=? WHERE voucher_no=? AND kind=1", string(raw), f.voucher).Error; err != nil {
				t.Fatal(err)
			}
			s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
			if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err == nil {
				t.Fatalf("bad metadata tuple %q accepted", name)
			}
			if countNormalizedOrigins(t, s, f.voucher) != 0 {
				t.Fatalf("bad tuple %q wrote origin", name)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// I9: original snapshot must be bound to intent/ticket under the held order lock.

func TestTask9b2bFix1OriginalSnapshotTamperIsCorruptZeroWrite(t *testing.T) {
	ctx := context.Background()
	for name, mutate := range map[string]func(t *testing.T, s *Store, f *legacyNormalizeFixture){
		"amount": func(t *testing.T, s *Store, f *legacyNormalizeFixture) {
			if err := s.db.Exec("UPDATE mall_orders SET amount_cent=? WHERE order_no=?", f.oldPrice+1, f.voucher).Error; err != nil {
				t.Fatal(err)
			}
		},
		"idem": func(t *testing.T, s *Store, f *legacyNormalizeFixture) {
			if err := s.db.Exec("UPDATE mall_orders SET idem_key=? WHERE order_no=?", "other:"+f.voucher, f.voucher).Error; err != nil {
				t.Fatal(err)
			}
		},
		"item-order-no": func(t *testing.T, s *Store, f *legacyNormalizeFixture) {
			if err := s.db.Exec("UPDATE mall_order_items SET order_no=? WHERE order_no=?", "M20261201120000999999", f.voucher).Error; err != nil {
				t.Fatal(err)
			}
		},
		"display-price": func(t *testing.T, s *Store, f *legacyNormalizeFixture) {
			if err := s.db.Exec("UPDATE mall_order_items SET price_snapshot_cent=? WHERE order_no=?", f.oldPrice+1, f.voucher).Error; err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := normalizeStore(t)
			f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
			mutate(t, s, f)
			s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
			_, err := s.NormalizeLegacySeckillOrder(ctx, f.voucher, f.cutoverID)
			if !errors.Is(err, ErrQuoteCorrupt) {
				t.Fatalf("%s tamper err=%v, want ErrQuoteCorrupt", name, err)
			}
			if countNormalizedOrigins(t, s, f.voucher) != 0 || quoteRowCount(t, s, f.voucher) != 0 {
				t.Fatalf("%s tamper wrote origin/quote", name)
			}
		})
	}
}

// TestTask9b2bFix1QueueLateOrderAllowed proves a legitimate queue-late order
// (order.CreatedAt >= ticket.CreatedAt, possibly after the frozen end) is accepted
// with the ORIGINAL created instant and the fixed frozen D.
func TestTask9b2bFix1QueueLateOrderAllowed(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// Move the order creation to just after the frozen end (legacy queue delay) and
	// keep the ticket earlier; created_ms stays the ticket's acceptance instant.
	late := time.UnixMilli(f.D + 5*time.Minute.Milliseconds())
	if err := s.db.Exec("UPDATE mall_orders SET created_at=? WHERE order_no=?", late, f.voucher).Error; err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.UnixMilli(f.D + time.Hour.Milliseconds()) }
	ord, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
	if err != nil {
		t.Fatalf("queue-late order rejected: %v", err)
	}
	origin := originOf(t, s, f.voucher)
	if origin.AcceptedAtMS != late.UnixMilli() {
		t.Fatalf("acceptedAt=%d want original order.CreatedAt=%d", origin.AcceptedAtMS, late.UnixMilli())
	}
	if origin.EndAtMS != f.D || ord.Quote.DiscountDeadline.UnixMilli() != f.D {
		t.Fatalf("frozen D moved: origin.End=%d quote.D=%d want %d", origin.EndAtMS, ord.Quote.DiscountDeadline.UnixMilli(), f.D)
	}
}

// TestTask9b2bFix1Policy3RejectsSAndNonCanonicalActivity proves the normalizer is
// M-only and binds the canonical legacy activity (goods/status/policy).
func TestTask9b2bFix1Policy3RejectsSAndNonCanonicalActivity(t *testing.T) {
	t.Run("s-voucher", func(t *testing.T) {
		s := normalizeStore(t)
		f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
		sVoucher := "S20261201120000000001"
		if err := s.db.Exec("UPDATE mall_orders SET order_no=? WHERE order_no=?", sVoucher, f.voucher).Error; err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			"UPDATE mall_order_items SET order_no=? WHERE order_no=?",
			"UPDATE seckill_orders SET voucher_no=? WHERE voucher_no=?",
			"UPDATE seckill_outbox SET voucher_no=? WHERE voucher_no=?",
		} {
			if err := s.db.Exec(q, sVoucher, f.voucher).Error; err != nil {
				t.Fatal(err)
			}
		}
		s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
		if _, err := s.NormalizeLegacySeckillOrder(context.Background(), sVoucher, f.cutoverID); err == nil {
			t.Fatal("S voucher normalized as policy3")
		}
	})
	t.Run("activity-not-status3", func(t *testing.T) {
		s := normalizeStore(t)
		f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
		if err := s.db.Exec("UPDATE seckill_activities SET status=2 WHERE id=?", f.activityID).Error; err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
		if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); !errors.Is(err, ErrQuoteCorrupt) {
			t.Fatalf("non-canonical activity err=%v, want ErrQuoteCorrupt", err)
		}
	})
}

// TestTask9b2bFix1ReplayAfterRepriceUsesOriginNotMutableAmount proves an idempotent
// normalization replay after a post-D reprice compares the ORIGIN frozen price, not
// the mutable order amount/display.
func TestTask9b2bFix1ReplayAfterRepriceUsesOriginNotMutableAmount(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// First normalization before D keeps the promotion quote.
	s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
		t.Fatal(err)
	}
	// Cross D: the order reprices to the ordinary amount and display price.
	s.now = func() time.Time { return time.UnixMilli(f.D + time.Minute.Milliseconds()) }
	if _, err := s.GetOrder(context.Background(), f.tenant, f.voucher); err != nil {
		t.Fatalf("post-D read: %v", err)
	}
	var gotVersion uint64
	if err := s.db.Raw("SELECT current_quote_version FROM mall_orders WHERE order_no=?", f.voucher).Scan(&gotVersion).Error; err != nil {
		t.Fatal(err)
	}
	if gotVersion != 2 {
		t.Fatalf("expected repriced quote v2, got %d", gotVersion)
	}
	// Replay must return the committed order, not a snapshot conflict.
	ord, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
	if err != nil {
		t.Fatalf("replay after reprice: %v", err)
	}
	if ord.Quote == nil || ord.Quote.Version != 2 || ord.Quote.AmountCent != f.ordinaryPrice {
		t.Fatalf("replay quote=%+v", ord.Quote)
	}
}

// ---------------------------------------------------------------------------
// helpers

var _ = mallsale.PolicyNormalizedLegacy
var _ = strings.TrimSpace
var _ atomic.Bool
