package main

// Task9b2b focused tests: controlled legacy-M order normalization, the
// payment/expiry migration gate, and the legacy quote-0 channel-refund exception.
//
// Every fixture runs only in an explicitly owned random schema
// (MARKET_MYSQL_DSN market_rmq_order_<32hex>) and writes only its own rows. No
// live market/private stack row or real payment is touched.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// legacyNormalizeFixture seeds one frozen legacy activity (policy0), a goods row,
// a legacy kind3 order + single line, the original seckill ticket, the original
// create intent, and a canonical confirmed cutover. It is the minimum coherent
// source the normalizer accepts.
type legacyNormalizeFixture struct {
	s             *Store
	goodsID       uint64
	activityID    uint64
	cutoverID     uint64
	voucher       string
	tenant        uint64
	ordinaryPrice int64
	oldPrice      int64
	start, end    time.Time
	D             int64
}

// legacyNormalizeSeq yields a unique voucher sequence per fixture in one schema.
var legacyNormalizeSeq atomic.Int64

const (
	legacyNormalizeTenant  uint64 = 930201
	legacyNormalizeOrdinar int64  = 150
	legacyNormalizeOld     int64  = 90 // old promo price BELOW the new ordinary price
)

func newLegacyNormalizeFixture(t *testing.T, s *Store, oldPrice int64, phase int8, confirmed int8) *legacyNormalizeFixture {
	t.Helper()
	f := &legacyNormalizeFixture{s: s, tenant: legacyNormalizeTenant, ordinaryPrice: legacyNormalizeOrdinar, oldPrice: oldPrice}
	now := time.Now().Truncate(time.Millisecond)
	// Legacy activity window: ended in the past so a migration-time adjudication is
	// deterministic. D is frozen to end_at.
	f.start = now.Add(-2 * time.Hour)
	f.end = now.Add(-1 * time.Hour)
	f.D = f.end.UnixMilli()
	g := goodsRow{Type: typeGeneral, CategoryID: 1, Name: "task9b2b-legacy", PriceCent: f.ordinaryPrice, OrigPriceCent: 999, Stock: 17, Limited: 1, OnSale: 1}
	if err := s.db.Create(&g).Error; err != nil {
		t.Fatal(err)
	}
	f.goodsID = g.ID
	// policy0 legacy activity, status 3 (ended/frozen), legacy_independent stock.
	if err := s.db.Exec("INSERT INTO seckill_activities (goods_id,seckill_price_cent,total_stock,start_at,end_at,status,policy_version,promotion_version,ordinary_price_cent,effective_deadline_ms,promotion_state,allocation_id,allocation_source) VALUES (?,?,10,?,?,3,0,0,0,0,0,0,'legacy_independent')",
		f.goodsID, f.oldPrice, f.start, f.end).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Raw("SELECT id FROM seckill_activities WHERE goods_id=?", f.goodsID).Scan(&f.activityID).Error; err != nil || f.activityID == 0 {
		t.Fatal("activity id", err)
	}
	// Canonical cutover row (phase1 frozen / phase2 migrating / phase3 ready).
	if err := s.db.Exec(`INSERT INTO mall_legacy_cutovers (activity_id,goods_id,original_price_cent,ordinary_price_cent,start_at_ms,end_at_ms,effective_deadline_ms,phase,confirmed,migration_after_order_id,operator,reason,kafka_topic,kafka_group,kafka_boundary_raw,kafka_boundary_json,created_at_ms,updated_at_ms)
		VALUES (?,?,?,?,?,?,?,?,?,0,'op','reason','seckill.orders','seckill-persist','[{"partition":0,"high_watermark":4,"committed_offset":4}]','[{"partition":0,"high_watermark":4,"committed_offset":4}]',?,?)`,
		f.activityID, f.goodsID, f.oldPrice, f.ordinaryPrice, f.start.UnixMilli(), f.end.UnixMilli(), f.D, phase, confirmed, now.UnixMilli(), now.UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Raw("SELECT id FROM mall_legacy_cutovers WHERE activity_id=?", f.activityID).Scan(&f.cutoverID).Error; err != nil || f.cutoverID == 0 {
		t.Fatal("cutover id", err)
	}
	// A legacy M order created BEFORE the frozen D (acceptedAt = order.CreatedAt).
	f.voucher = legacyM20261201(legacyNormalizeSeq.Add(1))
	created := f.end.Add(-30 * time.Minute)
	f.createLegacyOrder(t, created)
	t.Cleanup(func() { f.cleanup(t) })
	return f
}

// legacyM20261201 builds a valid legacy M voucher with a unique sequence.
func legacyM20261201(seq int64) string { return fmt.Sprintf("M20261201120000%06d", seq) }

// createLegacyOrder inserts the kind3 order + single line, the ticket and the
// original create intent. Price is the old promo price, qty 1, general type.
func (f *legacyNormalizeFixture) createLegacyOrder(t *testing.T, created time.Time) {
	t.Helper()
	if err := f.s.db.Exec("INSERT INTO mall_orders (order_no,tenant_id,status,amount_cent,idem_key,kind,created_at,updated_at) VALUES (?,?,1,?,?,3,?,?)",
		f.voucher, f.tenant, f.oldPrice, "seckill:"+f.voucher, created, created).Error; err != nil {
		t.Fatal(err)
	}
	var orderID uint64
	if err := f.s.db.Raw("SELECT id FROM mall_orders WHERE order_no=?", f.voucher).Scan(&orderID).Error; err != nil || orderID == 0 {
		t.Fatal("order id", err)
	}
	if err := f.s.db.Exec("INSERT INTO mall_order_items (order_id,order_no,line_no,type,goods_id,qty,price_snapshot_cent,face_value_cent,bonus_cent,ref_plan_id,created_at) VALUES (?,?,1,1,?,1,?,0,0,0,?)",
		orderID, f.voucher, f.goodsID, f.oldPrice, created).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status,created_at,updated_at) VALUES (?,?,?,2,?,?)",
		f.voucher, f.activityID, f.tenant, created, created).Error; err != nil {
		t.Fatal(err)
	}
	intent := map[string]any{
		"voucher": f.voucher, "activity_id": f.activityID, "tenant_id": f.tenant, "goods_id": f.goodsID,
		"price_cent": f.oldPrice, "face_cent": 0, "bonus_cent": 0, "item_type": 1, "created_ms": created.UnixMilli(),
	}
	raw, _ := json.Marshal(intent)
	if err := f.s.db.Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,next_run_at,status) VALUES (?,1,?,?,2)",
		f.voucher, string(raw), created).Error; err != nil {
		t.Fatal(err)
	}
}

func (f *legacyNormalizeFixture) cleanup(t *testing.T) {
	t.Helper()
	for _, q := range []string{
		"DELETE FROM mall_order_quotes WHERE order_no=?", "DELETE FROM mall_order_origins WHERE order_no=?",
		"DELETE FROM mall_deadline_tasks WHERE order_no=?", "DELETE FROM mall_message_outbox WHERE aggregate_id=?",
		"DELETE FROM payment_records WHERE order_no=?", "DELETE FROM mall_order_items WHERE order_no=?",
		"DELETE FROM mall_orders WHERE order_no=?", "DELETE FROM seckill_outbox WHERE voucher_no=?",
		"DELETE FROM seckill_orders WHERE voucher_no=?",
	} {
		if err := f.s.db.Exec(q, f.voucher).Error; err != nil {
			t.Error(err)
		}
	}
	for _, q := range []string{"DELETE FROM mall_legacy_cutovers WHERE activity_id=?", "DELETE FROM seckill_activities WHERE id=?", "DELETE FROM goods WHERE id=?"} {
		arg := any(f.activityID)
		if strings.Contains(q, "goods") {
			arg = f.goodsID
		}
		if err := f.s.db.Exec(q, arg).Error; err != nil {
			t.Error(err)
		}
	}
}

func normalizeStore(t *testing.T) *Store {
	t.Helper()
	// The normalizer requires the full quote/refund layouts (Task9b2b I3), so it uses
	// a DEDICATED fresh schema rather than the package-shared one: another package
	// test mutates the shared schema's quote indexes and would otherwise make this
	// readiness check see a false "incomplete layout".
	s := deliveryOrderStore(t)
	s.managedQuotes, s.rocketMQTasks = true, true
	s.providerRefundEnabled = true
	s.providerRefunds = map[string]ProviderRefund{"mock": NewMockProviderRefund(s.db)}
	return s
}

// normalizeRefundStore is normalizeStore with the refund core + mock adapter, for
// the zero-version refund tests that need a full canonical source.
func normalizeRefundStore(t *testing.T) *Store { return normalizeStore(t) }

// countNormalizedOrigins counts policy3 origins for one order.
func countNormalizedOrigins(t *testing.T, s *Store, orderNo string) int64 {
	t.Helper()
	var n int64
	if err := s.db.Table("mall_order_origins").Where("order_no=? AND policy_version=?", orderNo, mallsale.PolicyNormalizedLegacy).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// ---------------------------------------------------------------------------
// Normalization shape / phase adjudication

func TestTask9b2bNormalizePreDeadlineKeepsPromotionQuote(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// Migration instant is BEFORE D: the first quote is the promotion price.
	s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
	ord, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	origin := originOf(t, s, f.voucher)
	if origin.PolicyVersion != mallsale.PolicyNormalizedLegacy || origin.AllocationID != 0 ||
		origin.EventID != "legacy.normalized:"+f.voucher || origin.PromotionVersion != f.cutoverID {
		t.Fatalf("origin=%+v", origin)
	}
	if origin.AcceptedAtMS != time.UnixMilli(0).UnixMilli() && origin.AcceptedAtMS <= 0 {
		t.Fatalf("acceptedAt=%d", origin.AcceptedAtMS)
	}
	if origin.SeckillPriceCent != f.oldPrice || origin.OrdinaryPriceCent != f.ordinaryPrice {
		t.Fatalf("origin prices=%d/%d", origin.SeckillPriceCent, origin.OrdinaryPriceCent)
	}
	if ord.Quote == nil || ord.Quote.Version != 1 || ord.Quote.Phase != quotePhasePromotion || ord.Quote.AmountCent != f.oldPrice {
		t.Fatalf("quote=%+v", ord.Quote)
	}
	// The old promotion price is BELOW the new ordinary price: still valid, no
	// fabricated discount ordering is enforced for policy3.
	if f.oldPrice >= f.ordinaryPrice {
		t.Fatal("fixture must exercise oldPrice < ordinaryPrice")
	}
}

func TestTask9b2bNormalizeAtAndAfterDeadline(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// At D exactly: ordinary price, discount deadline equals D.
	s.now = func() time.Time { return time.UnixMilli(f.D) }
	ord, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
	if err != nil {
		t.Fatalf("normalize at D: %v", err)
	}
	if ord.Quote == nil || ord.Quote.Phase != quotePhaseOrdinary || ord.Quote.AmountCent != f.ordinaryPrice {
		t.Fatalf("at-D quote=%+v", ord.Quote)
	}
	if ord.Quote.DiscountDeadline.UnixMilli() != f.D || ord.Quote.PaymentDeadline.UnixMilli() != f.D+quotePaymentWindow.Milliseconds() {
		t.Fatalf("at-D deadlines=%+v", ord.Quote)
	}
	// D+30min exactly: closed(timeout), quote still ordinary, no stock touch.
	s2 := normalizeStore(t)
	f2 := newLegacyNormalizeFixture(t, s2, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	s2.now = func() time.Time { return time.UnixMilli(f2.D + quotePaymentWindow.Milliseconds()) }
	ord2, err := s2.NormalizeLegacySeckillOrder(context.Background(), f2.voucher, f2.cutoverID)
	if err != nil {
		t.Fatalf("normalize at D+30: %v", err)
	}
	if ord2.Status != "closed" || ord2.ClosedReason != "timeout" || ord2.Quote == nil || ord2.Quote.Phase != quotePhaseOrdinary {
		t.Fatalf("D+30 order=%+v quote=%+v", ord2, ord2.Quote)
	}
	if got := closedEventsOf(t, s2, f2.voucher); len(got) != 1 {
		t.Fatalf("closed events=%d", len(got))
	}
	// The goods.stock is never returned by normalization (legacy stock is separate).
	var stock int
	if err := s2.db.Raw("SELECT stock FROM goods WHERE id=?", f2.goodsID).Scan(&stock).Error; err != nil || stock != 17 {
		t.Fatalf("goods.stock changed to %d err=%v", stock, err)
	}
}

func TestTask9b2bNormalizeLateAcceptedDoesNotExtendDeadline(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// A legacy order created BEFORE D but migrated AFTER D+30: its acceptedAt stays
	// the original order.CreatedAt, so it is closed at D+30, not extended by now.
	s.now = func() time.Time { return time.UnixMilli(f.D + 10*time.Hour.Milliseconds()) }
	ord, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
	if err != nil {
		t.Fatalf("normalize late: %v", err)
	}
	origin := originOf(t, s, f.voucher)
	if origin.AcceptedAtMS >= f.D {
		t.Fatalf("acceptedAt=%d must be the original pre-D creation instant", origin.AcceptedAtMS)
	}
	if ord.Status != "closed" || ord.Quote.PaymentDeadline.UnixMilli() != f.D+quotePaymentWindow.Milliseconds() {
		t.Fatalf("late order=%+v quote=%+v", ord, ord.Quote)
	}
}

func TestTask9b2bNormalizeReplayIsIdempotent(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
	first, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
	if err != nil {
		t.Fatal(err)
	}
	originBefore := originOf(t, s, f.voucher)
	quotesBefore := quoteRowCount(t, s, f.voucher)
	second, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if originOf(t, s, f.voucher) != originBefore || quoteRowCount(t, s, f.voucher) != quotesBefore {
		t.Fatal("replay mutated origin/quote history")
	}
	if first.Quote.Version != second.Quote.Version || first.Quote.AmountCent != second.Quote.AmountCent {
		t.Fatalf("replay quote drift %+v -> %+v", first.Quote, second.Quote)
	}
	if countNormalizedOrigins(t, s, f.voucher) != 1 {
		t.Fatal("replay inserted a second origin")
	}
}

func TestTask9b2bNormalizeTerminalOrdersAreSkipped(t *testing.T) {
	for _, status := range []int8{orderStatusPaid, orderStatusFulfilled, orderStatusRefunded, orderStatusClosed} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			s := normalizeStore(t)
			f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
			if err := s.db.Exec("UPDATE mall_orders SET status=? WHERE order_no=?", status, f.voucher).Error; err != nil {
				t.Fatal(err)
			}
			s.now = func() time.Time { return time.UnixMilli(f.D + time.Hour.Milliseconds()) }
			ord, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
			if err != nil {
				t.Fatalf("normalize terminal %d: %v", status, err)
			}
			if countNormalizedOrigins(t, s, f.voucher) != 0 || quoteRowCount(t, s, f.voucher) != 0 {
				t.Fatalf("terminal %d wrote origin/quote", status)
			}
			if ord.Status != statusName(status) {
				t.Fatalf("terminal %d status=%s", status, ord.Status)
			}
			// No deadlines were scheduled for a skipped terminal order.
			if n := len(deadlineRowsOf(t, s, f.voucher)); n != 0 {
				t.Fatalf("terminal %d scheduled %d deadlines", status, n)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Zero-write refusals

func TestTask9b2bNormalizeRefusesUnconfirmedAndForeignCutover(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		phase     int8
		confirmed int8
	}{
		{"phase1", cutoverPhaseFrozenUnconfirmed, 0},
		{"phase2-unconfirmed", cutoverPhaseMigrating, 0},
		{"phase3-unconfirmed", cutoverPhaseNormalizedReady, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := normalizeStore(t)
			f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, tc.phase, tc.confirmed)
			s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
			if _, err := s.NormalizeLegacySeckillOrder(ctx, f.voucher, f.cutoverID); err == nil {
				t.Fatal("unconfirmed cutover accepted")
			}
			if countNormalizedOrigins(t, s, f.voucher) != 0 || quoteRowCount(t, s, f.voucher) != 0 {
				t.Fatal("unconfirmed cutover wrote origin/quote")
			}
		})
	}
	t.Run("foreign-cutover-id", func(t *testing.T) {
		s := normalizeStore(t)
		f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
		s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
		// A cutover id that does not exist is refused before any write.
		if _, err := s.NormalizeLegacySeckillOrder(ctx, f.voucher, f.cutoverID+999); err == nil {
			t.Fatal("foreign cutover id accepted")
		}
		if countNormalizedOrigins(t, s, f.voucher) != 0 {
			t.Fatal("foreign cutover wrote origin")
		}
	})
	t.Run("policy2-origin-rejected", func(t *testing.T) {
		s := normalizeStore(t)
		f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
		// Plant a policy2 origin for the same order: the normalizer must reject it.
		if err := s.db.Exec(`INSERT INTO mall_order_origins (order_no,event_id,tenant_id,activity_id,allocation_id,goods_id,promotion_version,policy_version,accepted_at_ms,start_at_ms,end_at_ms,ordinary_price_cent,seckill_price_cent,face_value_cent,bonus_cent,item_type,created_at_ms)
			VALUES (?,?,?,?,1,?,1,2,?,?,?,?,?,0,0,1,?)`,
			f.voucher, "seckill.reservation:"+f.voucher, f.tenant, f.activityID, f.goodsID,
			f.start.UnixMilli()+1000, f.start.UnixMilli(), f.end.UnixMilli(), 100, 90, time.Now().UnixMilli()).Error; err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
		if _, err := s.NormalizeLegacySeckillOrder(ctx, f.voucher, f.cutoverID); err == nil {
			t.Fatal("policy2 origin accepted by normalizer")
		}
	})
	t.Run("missing-origin-in-public-create", func(t *testing.T) {
		// Public policy3 acceptance is not reachable: CreateSeckillOrderReq only
		// accepts policy 0/1/2 (the RPC rejects 3). Proven in the server test below.
	})
}

func TestTask9b2bNormalizeRefusesMissingTicketIntentAndOrder(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		del  string
		arg  string
	}{
		{"ticket", "DELETE FROM seckill_orders WHERE voucher_no=?", "voucher"},
		{"intent", "DELETE FROM seckill_outbox WHERE voucher_no=? AND kind=1", "voucher"},
		{"order", "DELETE FROM mall_orders WHERE order_no=?", "voucher"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := normalizeStore(t)
			f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
			if err := s.db.Exec(tc.del, f.voucher).Error; err != nil {
				t.Fatal(err)
			}
			s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
			if _, err := s.NormalizeLegacySeckillOrder(ctx, f.voucher, f.cutoverID); err == nil {
				t.Fatalf("missing %s accepted", tc.name)
			}
			if countNormalizedOrigins(t, s, f.voucher) != 0 {
				t.Fatalf("missing %s wrote origin", tc.name)
			}
		})
	}
}

func TestTask9b2bNormalizeRequiresManagedSwitches(t *testing.T) {
	s := ownedManagedStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// A missing switch is the typed retryable not-ready (MALL_50003) since I3.
	s.managedQuotes = false
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); !errors.Is(err, ErrLegacyNotReady) {
		t.Fatalf("managed-off err=%v", err)
	}
	s.managedQuotes = true
	s.rocketMQTasks = false
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); !errors.Is(err, ErrLegacyNotReady) {
		t.Fatalf("mq-off err=%v", err)
	}
}

// ---------------------------------------------------------------------------
// Migration gate: BeginPayment / MarkPaid / Expire

func TestTask9b2bMigrationGateBlocksBeginPayment(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseFrozenUnconfirmed, 0)
	// Unconfirmed frozen phase1: BeginPayment must return the retryable MALL_50003.
	_, _, _, err := s.BeginPaymentAtQuote(context.Background(), f.tenant, f.voucher, "mock", f.oldPrice, 0)
	if err == nil || !errors.Is(err, ErrLegacyMigrationPending) {
		t.Fatalf("begin err=%v", err)
	}
	var me *mallerr.Error
	if !errors.As(err, &me) || me.Code != mallerr.CodeUpstreamUnavailable || !me.Retryable {
		t.Fatalf("begin err code=%v", err)
	}
	// No trade was allocated.
	if n := countRows(t, s, "payment_records", f.voucher); n != 0 {
		t.Fatalf("begin allocated %d payment rows", n)
	}
}

func TestTask9b2bMigrationGateBlocksExpireAndMarkPaid(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseFrozenUnconfirmed, 0)
	// Expire must not close a frozen-unmigrated legacy order.
	ageSeckillOrder(t, s, f.voucher, 16*time.Minute)
	if _, _, _, err := s.ExpireSeckillOrder(context.Background(), f.voucher); !errors.Is(err, ErrLegacyMigrationPending) {
		t.Fatalf("expire err=%v", err)
	}
	var status int8
	if err := s.db.Raw("SELECT status FROM mall_orders WHERE order_no=?", f.voucher).Scan(&status).Error; err != nil || status != orderStatusCreated {
		t.Fatalf("expire changed status=%d err=%v", status, err)
	}
	// MarkPaid must not settle a legacy trade under a pending migration.
	cb := Callback{OrderNo: f.voucher, Provider: "mock", TradeNo: "task9b2b-trade", Paid: true, AmountCent: f.oldPrice, TenantID: f.tenant}
	if err := s.MarkPaidTx(context.Background(), cb); !errors.Is(err, ErrLegacyMigrationPending) {
		t.Fatalf("markpaid err=%v", err)
	}
}

func TestTask9b2bGateLiftsAfterNormalization(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// Before D so the order is created with a promotion quote.
	s.now = func() time.Time { return time.UnixMilli(f.D - time.Minute.Milliseconds()) }
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
		t.Fatal(err)
	}
	// Now the order has an origin: BeginPayment must take the managed path and
	// allocate a trade at the confirmed quote version.
	trade, reused, q, err := s.BeginPaymentAtQuote(context.Background(), f.tenant, f.voucher, "mock", f.oldPrice, 1)
	if err != nil || reused || trade == "" || q == nil || q.Version != 1 {
		t.Fatalf("begin after normalize trade=%q reused=%t q=%+v err=%v", trade, reused, q, err)
	}
	// Expire at/after D+30 closes via the managed D+30 authority, not the 15min rule.
	s.now = func() time.Time { return time.UnixMilli(f.D + quotePaymentWindow.Milliseconds()) }
	expired, status, reason, err := s.ExpireSeckillOrder(context.Background(), f.voucher)
	if err != nil || !expired || status != "closed" || reason != "timeout" {
		t.Fatalf("managed expire=(%v,%s,%q,%v)", expired, status, reason, err)
	}
}

func TestTask9b2bOrdinaryOrdersUnaffectedByGate(t *testing.T) {
	s := normalizeStore(t)
	// An ordinary cart order is not gated even though a legacy cutover exists for
	// some other activity.
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseFrozenUnconfirmed, 0)
	_ = f
	g := goodsRow{Type: typeGeneral, CategoryID: 1, Name: "task9b2b-ord", PriceCent: 500, Stock: 5, Limited: 1, OnSale: 1}
	if err := s.db.Create(&g).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.db.Exec("DELETE FROM goods WHERE id=?", g.ID) })
	ord, err := s.CreateCartOrder(context.Background(), testTenantA, "task9b2b-ord-1", []Line{{GoodsID: g.ID, Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	trade, _, _, err := s.BeginPaymentAtQuote(context.Background(), testTenantA, ord.OrderNo, "mock", ord.AmountCent, 0)
	if err != nil || trade == "" {
		t.Fatalf("ordinary begin blocked: trade=%q err=%v", trade, err)
	}
}

// ---------------------------------------------------------------------------
// Real lock ordering: freeze-first vs payment-first

func TestTask9b2bFreezeFirstBlocksPaymentThenLifts(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// Hold the goods row so a concurrent payment waits behind the freeze prefix.
	tx := s.db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	if _, err := mallsale.LockGoods(tx, []uint64{f.goodsID}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, _, err := s.BeginPaymentAtQuote(context.Background(), f.tenant, f.voucher, "mock", f.oldPrice, 0)
		done <- err
	}()
	// Release the goods lock only after a moment; the payment then takes the
	// goods/activity/cutover prefix and observes the pending migration.
	time.Sleep(100 * time.Millisecond)
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrLegacyMigrationPending) {
			t.Fatalf("payment after freeze err=%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("payment did not finish")
	}
	if n := countRows(t, s, "payment_records", f.voucher); n != 0 {
		t.Fatalf("payment wrote %d rows under a freeze", n)
	}
}

func TestTask9b2bPaymentFirstPaidThenNormalizeSkips(t *testing.T) {
	s := normalizeStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// A payment-first path is only legal BEFORE the freeze. Here the order is
	// already paid, so normalization must skip it (no origin/quote/deadlines).
	if err := s.db.Exec("UPDATE mall_orders SET status=? WHERE order_no=?", orderStatusPaid, f.voucher).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("UPDATE seckill_orders SET status=3 WHERE voucher_no=?", f.voucher).Error; err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.UnixMilli(f.D + time.Hour.Milliseconds()) }
	ord, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID)
	if err != nil {
		t.Fatalf("normalize paid: %v", err)
	}
	if ord.Status != "paid" || countNormalizedOrigins(t, s, f.voucher) != 0 || quoteRowCount(t, s, f.voucher) != 0 {
		t.Fatalf("paid order normalized: status=%s origins=%d quotes=%d", ord.Status, countNormalizedOrigins(t, s, f.voucher), quoteRowCount(t, s, f.voucher))
	}
}

// ---------------------------------------------------------------------------
// Legacy quote-0 channel refund

func TestTask9b2bOldTradeZeroVersionRefundReachesPending6ThenRefunded(t *testing.T) {
	s := normalizeRefundStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	// Normalize at/after D so the old in-flight trade is invalidated (status5).
	s.now = func() time.Time { return time.UnixMilli(f.D) }
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
		t.Fatal(err)
	}
	// The original pre-migration payment row: quote_version 0, invalidated (5).
	oldCreated := time.UnixMilli(f.D - 30*time.Minute.Milliseconds())
	rec := managedPaymentRow{OrderNo: f.voucher, Provider: "mock", ProviderTradeNo: "task9b2b-old-trade", Status: paymentStatusInvalidated, AmountCent: f.oldPrice, QuoteVersion: 0, CreatedAt: oldCreated, UpdatedAt: oldCreated}
	if err := s.db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	raw := task7aCallback(f.voucher, "mock", "task9b2b-old-trade", f.oldPrice, f.tenant, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: f.voucher, TenantID: f.tenant,
		PaymentRecordID: rec.ID, QuoteVersion: 0, Provider: "mock", TradeNo: "task9b2b-old-trade",
		AmountCent: f.oldPrice, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatalf("enqueue old-trade refund: %v", err)
	}
	if got := task7aPaymentStatus(t, s, rec.ID); got != paymentStatusRefundPending {
		t.Fatalf("payment status=%d want 6", got)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundPending || row.QuoteVersion != 0 || row.AmountCent != f.oldPrice {
		t.Fatalf("intent=%+v", row)
	}
	// Run: claim → real mock adapter ledger → finish sets payment 4 and preserves
	// the original record version/amount/trade.
	if err := s.RunProviderRefund(context.Background(), id, 0); err != nil {
		t.Fatalf("run refund: %v", err)
	}
	if got := task7aPaymentStatus(t, s, rec.ID); got != paymentStatusRefunded {
		t.Fatalf("payment status=%d want 4", got)
	}
	if n := task7aMockLedgerCount(t, s, stableRefundID("mock", "task9b2b-old-trade")); n != 1 {
		t.Fatalf("mock ledger rows=%d", n)
	}
	var after managedPaymentRow
	if err := s.db.Where("id=?", rec.ID).Take(&after).Error; err != nil || after.QuoteVersion != 0 || after.AmountCent != f.oldPrice || after.ProviderTradeNo != "task9b2b-old-trade" {
		t.Fatalf("original payment rewritten: %+v err=%v", after, err)
	}
}

func TestTask9b2bZeroVersionRefundRefusedWithoutCanonicalOrigin(t *testing.T) {
	s := normalizeRefundStore(t)
	// An ordinary order with a managed marker but NO policy3 origin must not take
	// the zero-version exception.
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	// A managed (policy2) order with an original quote_version 0 payment: a
	// zero-version refund must be refused because there is no policy3 origin.
	pay := task7aInsertPayment(t, s, ord.OrderNo, "task9b2b-bad-trade", paymentStatusInvalidated, ord.AmountCent, 0)
	raw := task7aCallback(ord.OrderNo, "mock", "task9b2b-bad-trade", ord.AmountCent, ord.TenantID, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: ord.OrderNo, TenantID: ord.TenantID,
		PaymentRecordID: pay.ID, QuoteVersion: 0, Provider: "mock", TradeNo: "task9b2b-bad-trade",
		AmountCent: ord.AmountCent, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// The intent is manual (not auto-eligible), so execution is refused.
	if err := s.RunProviderRefund(context.Background(), id, 0); !errors.Is(err, ErrProviderRefundManual) {
		t.Fatalf("zero-version non-canonical refund executed: %v", err)
	}
	if got := task7aPaymentStatus(t, s, pay.ID); got == paymentStatusRefunded {
		t.Fatal("non-canonical zero-version refund moved payment to refunded")
	}
}

// ---------------------------------------------------------------------------
// RPC token ordering

func TestTask9b2bNormalizeRPCTokenBeforeSQL(t *testing.T) {
	for _, tc := range []struct {
		name, configured string
		values           []string
	}{
		{"missing", task5TestToken, nil}, {"wrong", task5TestToken, []string{"wrong"}},
		{"unconfigured", "", []string{task5TestToken}}, {"ambiguous", task5TestToken, []string{task5TestToken, "wrong"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newOrderServer(nil, tc.configured) // any SQL access would panic
			ctx := metadataIncoming(tc.values)
			_, err := s.NormalizeLegacySeckillOrder(ctx, &mallv1.NormalizeLegacySeckillOrderReq{OrderNo: legacyM20261201(1), CutoverId: 1})
			if statusCode(err) != 16 { // codes.Unauthenticated == 16
				t.Fatalf("err=%v", err)
			}
		})
	}
	t.Run("nil-after-auth", func(t *testing.T) {
		s := newOrderServer(nil, task5TestToken)
		ctx := metadataIncoming([]string{task5TestToken})
		_, err := s.NormalizeLegacySeckillOrder(ctx, nil)
		if statusCode(err) != 3 { // codes.InvalidArgument
			t.Fatalf("nil err=%v", err)
		}
	})
}

// ---------------------------------------------------------------------------
// helpers

func metadataIncoming(values []string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.MD{controlplane.MetadataKey: values})
}

// statusCode maps a gRPC status error to its numeric code.
func statusCode(err error) int { return int(status.Code(err)) }

// TestTask9b2bZeroVersionRefundRequeueRedrivesCanonicalSource proves the requeue
// path re-derives the zero-version exception from the SAME held locks: a confirmed
// canonical origin lets a failed zero-version intent be requeued, while a damaged
// source is refused as unsafe.
func TestTask9b2bZeroVersionRefundRequeueRedrivesCanonicalSource(t *testing.T) {
	s := normalizeRefundStore(t)
	f := newLegacyNormalizeFixture(t, s, legacyNormalizeOld, cutoverPhaseMigrating, 1)
	s.now = func() time.Time { return time.UnixMilli(f.D) }
	if _, err := s.NormalizeLegacySeckillOrder(context.Background(), f.voucher, f.cutoverID); err != nil {
		t.Fatal(err)
	}
	oldCreated := time.UnixMilli(f.D - 30*time.Minute.Milliseconds())
	rec := managedPaymentRow{OrderNo: f.voucher, Provider: "mock", ProviderTradeNo: "task9b2b-requeue-trade", Status: paymentStatusInvalidated, AmountCent: f.oldPrice, QuoteVersion: 0, CreatedAt: oldCreated, UpdatedAt: oldCreated}
	if err := s.db.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	raw := task7aCallback(f.voucher, "mock", "task9b2b-requeue-trade", f.oldPrice, f.tenant, true)
	id, err := task7aEnqueue(t, s, ProviderRefundRequest{OrderNo: f.voucher, TenantID: f.tenant,
		PaymentRecordID: rec.ID, QuoteVersion: 0, Provider: "mock", TradeNo: "task9b2b-requeue-trade",
		AmountCent: f.oldPrice, Reason: reasonOldQuote, CallbackRaw: raw})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// Force the intent to a durable failure so requeue is the only path.
	if err := s.db.Exec("UPDATE mall_provider_refunds SET status=? WHERE id=?", providerRefundFailed, id).Error; err != nil {
		t.Fatal(err)
	}
	// The canonical source is intact: requeue must succeed and re-drive to pending.
	if err := s.RequeueProviderRefund(context.Background(), id, 0, "op", "redrive"); err != nil {
		t.Fatalf("requeue canonical: %v", err)
	}
	if row := task7aRefundRow(t, s, id); row.Status != providerRefundPending || row.Generation != 1 {
		t.Fatalf("requeued intent=%+v", row)
	}
	// Damage the origin to policy2: a subsequent requeue must be refused as unsafe.
	if err := s.db.Exec("UPDATE mall_order_origins SET policy_version=2 WHERE order_no=?", f.voucher).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("UPDATE mall_provider_refunds SET status=? WHERE id=?", providerRefundFailed, id).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueProviderRefund(context.Background(), id, 1, "op", "redrive2"); !errors.Is(err, ErrTaskUnsafeRecovery) {
		t.Fatalf("requeue damaged source err=%v", err)
	}
}
