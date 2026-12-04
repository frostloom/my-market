package main

// Task 6b1 focused tests: confirmed quotation, payment binding and managed read
// surfaces. New fixtures require an explicitly owned random schema (never the
// deploy/compose fallback), so a plain `go test` without an owned DSN fails fast
// instead of touching a live market database.

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"gorm.io/gorm"

	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/protobuf/proto"
)

// ownedManagedSchemaName accepts only the disposable random schemas this task
// owns: market_rmq_order_<32 hex> or market_delivery_<32 hex>.
func ownedManagedSchemaName(name string) bool {
	for _, prefix := range []string{"market_rmq_order_", "market_delivery_"} {
		if strings.HasPrefix(name, prefix) {
			suffix := strings.TrimPrefix(name, prefix)
			if len(suffix) != 32 {
				return false
			}
			_, err := hex.DecodeString(suffix)
			return err == nil
		}
	}
	return false
}

func ownedManagedStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("MARKET_MYSQL_DSN")
	cfg, err := mysqldrv.ParseDSN(dsn)
	if err != nil || !ownedManagedSchemaName(cfg.DBName) {
		t.Fatalf("Task6b1 fixtures require MARKET_MYSQL_DSN pointing at an owned random schema "+
			"(market_rmq_order_<32hex> / market_delivery_<32hex>); got %q", cfg.DBName)
	}
	s, err := OpenStore(dsn)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.managedQuotes, s.rocketMQTasks = true, true
	return s
}

// ---------------------------------------------------------------------------
// Read surfaces

func Test6b1GetOrderRefreshesManagedQuote(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	D := time.UnixMilli(f.deadline())
	tenant := ord.TenantID

	// Before D: the promotion quote is returned unchanged.
	s.now = func() time.Time { return D.Add(-time.Minute) }
	got, err := s.GetOrder(context.Background(), tenant, ord.OrderNo)
	if err != nil {
		t.Fatal(err)
	}
	if got.Quote == nil || got.Quote.Version != 1 || got.Quote.Phase != quotePhasePromotion || got.Quote.AmountCent != f.seckill {
		t.Fatalf("pre-D quote=%+v", got.Quote)
	}
	if quoteRowCount(t, s, ord.OrderNo) != 1 {
		t.Fatal("pre-D read appended a version")
	}

	// At D: the read refreshes exactly once and returns the ordinary quote.
	s.now = func() time.Time { return D }
	got, err = s.GetOrder(context.Background(), tenant, ord.OrderNo)
	if err != nil {
		t.Fatal(err)
	}
	if got.Quote == nil || got.Quote.Version != 2 || got.Quote.Phase != quotePhaseOrdinary || got.Quote.AmountCent != f.ordinary {
		t.Fatalf("cross-D quote=%+v", got.Quote)
	}
	if got.AmountCent != f.ordinary || got.Items[0].PriceCent != f.ordinary {
		t.Fatalf("cross-D order amount/item price=%d/%d", got.AmountCent, got.Items[0].PriceCent)
	}
	if quoteRowCount(t, s, ord.OrderNo) != 2 {
		t.Fatal("cross-D read did not append exactly one version")
	}
	if _, err := s.GetOrder(context.Background(), tenant, ord.OrderNo); err != nil {
		t.Fatal(err)
	}
	if quoteRowCount(t, s, ord.OrderNo) != 2 {
		t.Fatal("repeat read appended another version")
	}

	// Other tenant: 404 before any refresh write.
	before := quoteRowCount(t, s, ord.OrderNo)
	originBefore := originOf(t, s, ord.OrderNo)
	_, err = s.GetOrder(context.Background(), tenant+1, ord.OrderNo)
	assertMallCode(t, err, mallerr.CodeOrderNotFound)
	if quoteRowCount(t, s, ord.OrderNo) != before || originOf(t, s, ord.OrderNo) != originBefore {
		t.Fatal("other-tenant read wrote quote/origin state")
	}
}

func Test6b1ListOrdersRefreshesManagedCandidates(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord1, _ := createPromotionOrder(t, s, f)
	ord2, _ := createPromotionOrder(t, s, f)
	ord3, _ := createPromotionOrder(t, s, f)
	base := time.UnixMilli(f.deadline()).Add(-2 * time.Hour)
	for i, no := range []string{ord1.OrderNo, ord2.OrderNo, ord3.OrderNo} {
		if err := s.db.Exec("UPDATE mall_orders SET created_at=? WHERE order_no=?", base.Add(time.Duration(i)*time.Minute), no).Error; err != nil {
			t.Fatal(err)
		}
	}
	s.now = func() time.Time { return time.UnixMilli(f.deadline()) }
	tenant := ord1.TenantID
	page1, err := s.ListOrders(context.Background(), tenant, PageReq{PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Orders) != 2 || !page1.HasMore || page1.NextCursor == "" {
		t.Fatalf("page1=%+v", page1)
	}
	seen := map[string]bool{}
	for _, o := range page1.Orders {
		if o.Quote == nil || o.Quote.Version != 2 || o.Quote.Phase != quotePhaseOrdinary || o.AmountCent != f.ordinary {
			t.Fatalf("page1 order %s quote=%+v amount=%d", o.OrderNo, o.Quote, o.AmountCent)
		}
		seen[o.OrderNo] = true
	}
	page2, err := s.ListOrders(context.Background(), tenant, PageReq{PageSize: 2, Cursor: page1.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Orders) != 1 || page2.HasMore || page2.NextCursor != "" {
		t.Fatalf("page2=%+v", page2)
	}
	if seen[page2.Orders[0].OrderNo] {
		t.Fatal("pagination duplicated a candidate")
	}
	if page2.Orders[0].Quote == nil || page2.Orders[0].Quote.Version != 2 {
		t.Fatalf("page2 quote=%+v", page2.Orders[0].Quote)
	}
	for _, no := range []string{ord1.OrderNo, ord2.OrderNo, ord3.OrderNo} {
		if quoteRowCount(t, s, no) != 2 {
			t.Fatalf("%s did not refresh exactly once", no)
		}
	}
}

func Test6b1FlagOffManagedMarkerRejected(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	off := &Store{db: s.db}
	ctx := context.Background()

	if _, err := off.GetOrder(ctx, ord.TenantID, ord.OrderNo); err == nil {
		t.Fatal("flag-off GetOrder processed a managed marker as legacy")
	}
	if _, err := off.getOrderByNo(ctx, ord.OrderNo); err == nil {
		t.Fatal("flag-off getOrderByNo processed a managed marker as legacy")
	}
	if _, _, _, _, err := off.SeckillOrderState(ctx, ord.OrderNo); err == nil {
		t.Fatal("flag-off SeckillOrderState processed a managed marker as legacy")
	}
	if _, _, _, err := off.ExpireSeckillOrder(ctx, ord.OrderNo); err == nil {
		t.Fatal("flag-off ExpireSeckillOrder processed a managed marker as legacy")
	}
	if _, _, err := off.BeginPaymentTx(ctx, ord.TenantID, ord.OrderNo, "mock", f.seckill); err == nil {
		t.Fatal("flag-off BeginPaymentTx processed a managed marker as legacy")
	}
	if err := off.MarkPaidTx(ctx, Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "flag-off", Paid: true, AmountCent: f.seckill}); err == nil {
		t.Fatal("flag-off MarkPaidTx processed a managed marker as legacy")
	}
	if row := managedOrderOf(t, s, ord.OrderNo); row.Status != orderStatusCreated || row.AmountCent != f.seckill {
		t.Fatalf("flag-off calls wrote order state: %+v", row)
	}
	var payments, tasks int64
	if err := s.db.Table("payment_records").Where("order_no=?", ord.OrderNo).Count(&payments).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Table("fulfillment_tasks").Where("order_no=?", ord.OrderNo).Count(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if payments != 0 || tasks != 0 {
		t.Fatalf("flag-off calls wrote payments=%d tasks=%d", payments, tasks)
	}
}

// ---------------------------------------------------------------------------
// Strict integrity / clock monotonicity

func Test6b1RefreshRejectsCorruptQuoteIntegrity(t *testing.T) {
	D := func(f *managedFixture) time.Time { return time.UnixMilli(f.deadline()) }
	for name, damage := range map[string]func(t *testing.T, s *Store, f *managedFixture, ord *Order){
		"row-amount": func(t *testing.T, s *Store, f *managedFixture, ord *Order) {
			if err := s.db.Exec("UPDATE mall_orders SET amount_cent=amount_cent+1 WHERE order_no=?", ord.OrderNo).Error; err != nil {
				t.Fatal(err)
			}
		},
		"quote-amount": func(t *testing.T, s *Store, f *managedFixture, ord *Order) {
			if err := s.db.Exec("UPDATE mall_order_quotes SET amount_cent=amount_cent+1 WHERE order_no=?", ord.OrderNo).Error; err != nil {
				t.Fatal(err)
			}
		},
		"wrong-payment-deadline": func(t *testing.T, s *Store, f *managedFixture, ord *Order) {
			if err := s.db.Exec("UPDATE mall_order_quotes SET payment_deadline_ms=payment_deadline_ms+60000 WHERE order_no=?", ord.OrderNo).Error; err != nil {
				t.Fatal(err)
			}
		},
		"wrong-phase-amount": func(t *testing.T, s *Store, f *managedFixture, ord *Order) {
			if err := s.db.Exec("UPDATE mall_order_quotes SET price_phase='ordinary' WHERE order_no=?", ord.OrderNo).Error; err != nil {
				t.Fatal(err)
			}
		},
		"item-price": func(t *testing.T, s *Store, f *managedFixture, ord *Order) {
			if err := s.db.Exec("UPDATE mall_order_items SET price_snapshot_cent=price_snapshot_cent+1 WHERE order_no=?", ord.OrderNo).Error; err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := ownedManagedStore(t)
			f := newManagedFixture(t, s, typeGeneral, 0, 0)
			ord, _ := createPromotionOrder(t, s, f)
			damage(t, s, f, ord)
			before := quoteRowCount(t, s, ord.OrderNo)
			_, _, err := func() (Quote, QuoteTransition, error) {
				var q Quote
				var tr QuoteTransition
				err := s.db.Transaction(func(tx *gorm.DB) error {
					var e error
					q, tr, e = s.RefreshQuoteTx(context.Background(), tx, ord.OrderNo, D(f))
					return e
				})
				return q, tr, err
			}()
			if err == nil {
				t.Fatal("corrupt quote integrity was repaired instead of rejected")
			}
			if quoteRowCount(t, s, ord.OrderNo) != before {
				t.Fatal("corrupt integrity refresh wrote history")
			}
		})
	}
}

func Test6b1RefreshRejectsTerminalCorruptOrigin(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	if err := s.db.Exec("UPDATE mall_orders SET status=? WHERE order_no=?", orderStatusPaid, ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("UPDATE mall_order_origins SET ordinary_price_cent=ordinary_price_cent+1 WHERE order_no=?", ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		_, _, e := s.RefreshQuoteTx(context.Background(), tx, ord.OrderNo, time.UnixMilli(f.deadline()).Add(time.Hour))
		return e
	})
	if err == nil {
		t.Fatal("terminal order with corrupt origin was accepted")
	}
}

func Test6b1ClockBackwardNeverRePromotes(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	D := time.UnixMilli(f.deadline())
	if _, tr := refresh(t, s, ord.OrderNo, D); !tr.Repriced {
		t.Fatalf("expected cross-D reprice: %+v", tr)
	}
	if q := quoteOf(t, s, ord.OrderNo, 2); q.Phase != quotePhaseOrdinary {
		t.Fatalf("quote v2=%+v", q)
	}
	// A backward clock must not resurrect the promotion price.
	err := s.db.Transaction(func(tx *gorm.DB) error {
		_, _, e := s.RefreshQuoteTx(context.Background(), tx, ord.OrderNo, D.Add(-time.Minute))
		return e
	})
	if err == nil {
		t.Fatal("backward clock re-promoted an ordinary quote")
	}
	if quoteRowCount(t, s, ord.OrderNo) != 2 {
		t.Fatal("backward clock appended a version")
	}
	if q := quoteOf(t, s, ord.OrderNo, 2); q.Phase != quotePhaseOrdinary || q.AmountCent != f.ordinary {
		t.Fatalf("backward clock changed current quote: %+v", q)
	}
}

// ---------------------------------------------------------------------------
// Expiry / refunds

func Test6b1ExpireManagedUsesFinalDeadline(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	D := time.UnixMilli(f.deadline())
	ctx := context.Background()

	s.now = func() time.Time { return D }
	expired, status, reason, err := s.ExpireSeckillOrder(ctx, ord.OrderNo)
	if err != nil || expired || status != "created" || reason != "" {
		t.Fatalf("expire at D = (%v,%s,%q,%v); D must not return stock", expired, status, reason, err)
	}
	s.now = func() time.Time { return D.Add(30*time.Minute - time.Millisecond) }
	if expired, status, _, err = s.ExpireSeckillOrder(ctx, ord.OrderNo); err != nil || expired || status != "created" {
		t.Fatalf("expire before D+30m = (%v,%s,%v)", expired, status, err)
	}
	s.now = func() time.Time { return D.Add(30 * time.Minute) }
	expired, status, reason, err = s.ExpireSeckillOrder(ctx, ord.OrderNo)
	if err != nil || !expired || status != "closed" || reason != "timeout" {
		t.Fatalf("expire at D+30m = (%v,%s,%q,%v)", expired, status, reason, err)
	}
	if expired, status, _, err = s.ExpireSeckillOrder(ctx, ord.OrderNo); err != nil || !expired || status != "closed" {
		t.Fatalf("repeat expire = (%v,%s,%v)", expired, status, err)
	}
}

func Test6b1ManagedRefundNotReady(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	if err := s.db.Exec("UPDATE mall_orders SET status=? WHERE order_no=?", orderStatusPaid, ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	err := s.RefundPaid(context.Background(), ord.TenantID, ord.OrderNo)
	var me *mallerr.Error
	if !errors.As(err, &me) || me.Code != mallerr.CodeUpstreamUnavailable {
		t.Fatalf("managed RefundPaid err=%v", err)
	}
	if _, err := s.RefundFulfilled(context.Background(), ord.TenantID, ord.OrderNo); !errors.As(err, &me) || me.Code != mallerr.CodeUpstreamUnavailable {
		t.Fatalf("managed RefundFulfilled err=%v", err)
	}
	if row := managedOrderOf(t, s, ord.OrderNo); row.Status != orderStatusPaid {
		t.Fatalf("managed refund changed status: %+v", row)
	}
}

// ---------------------------------------------------------------------------
// Payment binding / callback adjudication

func managedPaymentRowOf(t *testing.T, s *Store, orderNo, trade string) managedPaymentRow {
	t.Helper()
	var row managedPaymentRow
	if err := s.db.Where("order_no=? AND provider_trade_no=?", orderNo, trade).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func insertManagedPayment(t *testing.T, s *Store, orderNo, trade string, status int8, version uint64, amount int64) {
	t.Helper()
	if err := s.db.Exec("INSERT INTO payment_records (order_no,provider,provider_trade_no,status,amount_cent,quote_version,created_at,updated_at) VALUES (?,?,?,?,?,?,NOW(3),NOW(3))",
		orderNo, "mock", trade, status, amount, version).Error; err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, s *Store, table, orderNo string) int64 {
	t.Helper()
	var n int64
	if err := s.db.Table(table).Where("order_no=?", orderNo).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func Test6b1MarkPaidUnknownOrWrongTradeCannotPay(t *testing.T) {
	for _, tc := range []struct {
		name   string
		trade  string
		amount int64
		setup  func(t *testing.T, s *Store, ord *Order)
	}{
		{name: "unknown-trade", trade: "unknown-1", amount: quoteTestSeckill},
		{name: "wrong-amount", trade: "known-wrong", amount: quoteTestSeckill + 1, setup: func(t *testing.T, s *Store, ord *Order) {
			insertManagedPayment(t, s, ord.OrderNo, "known-wrong", paymentStatusCreated, 1, quoteTestSeckill)
		}},
		{name: "closed-order", trade: "known-closed", amount: quoteTestSeckill, setup: func(t *testing.T, s *Store, ord *Order) {
			insertManagedPayment(t, s, ord.OrderNo, "known-closed", paymentStatusCreated, 1, quoteTestSeckill)
			if err := s.db.Exec("UPDATE mall_orders SET status=?,closed_reason=?,closed_at=NOW(3) WHERE order_no=?", orderStatusClosed, closedReasonTimeout, ord.OrderNo).Error; err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := ownedManagedStore(t)
			f := newManagedFixture(t, s, typeGeneral, 0, 0)
			ord, _ := createPromotionOrder(t, s, f)
			if tc.setup != nil {
				tc.setup(t, s, ord)
			}
			err := s.MarkPaidTx(context.Background(), Callback{
				OrderNo: ord.OrderNo, Provider: "mock", TradeNo: tc.trade, Paid: true, AmountCent: tc.amount, TenantID: ord.TenantID,
			})
			if err == nil {
				t.Fatal("unsafe success callback was ACKed as paid")
			}
			var me *mallerr.Error
			if !errors.As(err, &me) || me.Code != mallerr.CodeUpstreamUnavailable || !me.Retryable {
				t.Fatalf("want retryable MALL_50003 provider-refund-required, got %v", err)
			}
			if row := managedOrderOf(t, s, ord.OrderNo); row.Status == orderStatusPaid {
				t.Fatalf("unsafe callback paid the order: %+v", row)
			}
			if n := countRows(t, s, "fulfillment_tasks", ord.OrderNo); n != 0 {
				t.Fatalf("unsafe callback enqueued %d fulfillment tasks", n)
			}
			if n := countRows(t, s, "payment_records", ord.OrderNo); n > 1 {
				t.Fatalf("unsafe callback inserted extra payment rows: %d", n)
			}
			var refunded int64
			if err := s.db.Raw("SELECT COUNT(*) FROM payment_records WHERE order_no=? AND status=?", ord.OrderNo, paymentStatusRefunded).Scan(&refunded).Error; err != nil || refunded != 0 {
				t.Fatalf("unsafe callback faked a SQL refund: %d %v", refunded, err)
			}
		})
	}
}

func Test6b1MarkPaidOldVersionCallbackRejected(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	insertManagedPayment(t, s, ord.OrderNo, "old-version", paymentStatusCreated, 1, quoteTestSeckill)
	if _, tr := refresh(t, s, ord.OrderNo, time.UnixMilli(f.deadline())); !tr.Repriced {
		t.Fatalf("expected reprice: %+v", tr)
	}
	s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(time.Minute) }
	if rec := managedPaymentRowOf(t, s, ord.OrderNo, "old-version"); rec.Status != paymentStatusInvalidated {
		t.Fatalf("old in-flight payment status=%d want invalidated", rec.Status)
	}
	err := s.MarkPaidTx(context.Background(), Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "old-version", Paid: true, AmountCent: quoteTestSeckill, TenantID: ord.TenantID})
	var me *mallerr.Error
	if !errors.As(err, &me) || me.Code != mallerr.CodeUpstreamUnavailable {
		t.Fatalf("old-version callback err=%v", err)
	}
	if row := managedOrderOf(t, s, ord.OrderNo); row.Status != orderStatusCreated {
		t.Fatalf("old-version callback changed order: %+v", row)
	}
	if rec := managedPaymentRowOf(t, s, ord.OrderNo, "old-version"); rec.Status != paymentStatusInvalidated {
		t.Fatalf("invalidated payment revived to %d", rec.Status)
	}
}

func Test6b1MarkPaidKnownTradePaysAndRecovers(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	insertManagedPayment(t, s, ord.OrderNo, "known-ok", paymentStatusFailed, 1, quoteTestSeckill)
	if err := s.MarkPaidTx(context.Background(), Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "known-ok", Paid: true, AmountCent: quoteTestSeckill, TenantID: ord.TenantID}); err != nil {
		t.Fatalf("failed-same-version recovery: %v", err)
	}
	if row := managedOrderOf(t, s, ord.OrderNo); row.Status != orderStatusPaid {
		t.Fatalf("order not paid: %+v", row)
	}
	if rec := managedPaymentRowOf(t, s, ord.OrderNo, "known-ok"); rec.Status != paymentStatusPaid || rec.QuoteVersion != 1 || rec.AmountCent != quoteTestSeckill {
		t.Fatalf("payment row=%+v", rec)
	}
	if n := countRows(t, s, "fulfillment_tasks", ord.OrderNo); n != 1 {
		t.Fatalf("fulfillment tasks=%d want 1", n)
	}
	// Same paid replay: no duplicate effect.
	if err := s.MarkPaidTx(context.Background(), Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "known-ok", Paid: true, AmountCent: quoteTestSeckill, TenantID: ord.TenantID}); err != nil {
		t.Fatalf("paid replay: %v", err)
	}
	if n := countRows(t, s, "fulfillment_tasks", ord.OrderNo); n != 1 {
		t.Fatalf("paid replay duplicated fulfillment: %d", n)
	}
	// Contradictory failure callback does not downgrade paid.
	if err := s.MarkPaidTx(context.Background(), Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "known-ok", Paid: false, AmountCent: quoteTestSeckill, TenantID: ord.TenantID}); err != nil {
		t.Fatalf("contradictory failure: %v", err)
	}
	if rec := managedPaymentRowOf(t, s, ord.OrderNo, "known-ok"); rec.Status != paymentStatusPaid {
		t.Fatalf("failure callback downgraded paid to %d", rec.Status)
	}
}

func Test6b1MarkPaidTenantCheckedUnderLock(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	insertManagedPayment(t, s, ord.OrderNo, "tenant-trade", paymentStatusCreated, 1, quoteTestSeckill)
	err := s.MarkPaidTx(context.Background(), Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "tenant-trade", Paid: true, AmountCent: quoteTestSeckill, TenantID: ord.TenantID + 1})
	assertMallCode(t, err, mallerr.CodeOrderNotFound)
	if row := managedOrderOf(t, s, ord.OrderNo); row.Status != orderStatusCreated {
		t.Fatalf("wrong-tenant callback wrote order: %+v", row)
	}
	if rec := managedPaymentRowOf(t, s, ord.OrderNo, "tenant-trade"); rec.Status != paymentStatusCreated {
		t.Fatalf("wrong-tenant callback wrote payment: %+v", rec)
	}
}

func Test6b1BeginPaymentAtQuoteConfirmation(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	D := time.UnixMilli(f.deadline())
	ctx := context.Background()
	tenant := ord.TenantID

	// Missing/stale confirmation: typed quote-changed, no trade allocated.
	_, _, _, err := s.BeginPaymentAtQuote(ctx, tenant, ord.OrderNo, "mock", quoteTestSeckill, 0)
	var qe *QuoteChangedError
	if !errors.As(err, &qe) || qe.Current.Version != 1 || qe.Current.AmountCent != quoteTestSeckill {
		t.Fatalf("missing version err=%v", err)
	}
	if _, _, _, err := s.BeginPaymentAtQuote(ctx, tenant, ord.OrderNo, "mock", quoteTestSeckill+1, 1); !errors.As(err, &qe) {
		t.Fatalf("wrong amount err=%v", err)
	}
	if n := countRows(t, s, "payment_records", ord.OrderNo); n != 0 {
		t.Fatalf("mismatched confirmation allocated %d trades", n)
	}

	// Exact confirmation allocates one trade bound to version/amount/provider.
	trade, reused, q, err := s.BeginPaymentAtQuote(ctx, tenant, ord.OrderNo, "mock", quoteTestSeckill, 1)
	if err != nil || reused || trade == "" || q == nil || q.Version != 1 {
		t.Fatalf("exact confirmation = (%q,%v,%+v,%v)", trade, reused, q, err)
	}
	rec := managedPaymentRowOf(t, s, ord.OrderNo, trade)
	if rec.Status != paymentStatusCreated || rec.QuoteVersion != 1 || rec.AmountCent != quoteTestSeckill || rec.Provider != "mock" {
		t.Fatalf("payment row=%+v", rec)
	}
	// Same confirmation reuses the same trade.
	trade2, reused2, _, err := s.BeginPaymentAtQuote(ctx, tenant, ord.OrderNo, "mock", quoteTestSeckill, 1)
	if err != nil || !reused2 || trade2 != trade {
		t.Fatalf("reuse = (%q,%v,%v)", trade2, reused2, err)
	}
	// Foreign provider in flight is a conflict, never a takeover.
	if _, _, _, err := s.BeginPaymentAtQuote(ctx, tenant, ord.OrderNo, "stripe", quoteTestSeckill, 1); err == nil {
		t.Fatal("foreign provider reused another provider's trade")
	}

	// Cross-D with the old confirmed version: refresh commits, then typed 409.
	s.now = func() time.Time { return D }
	_, _, q, err = s.BeginPaymentAtQuote(ctx, tenant, ord.OrderNo, "mock", quoteTestSeckill, 1)
	if !errors.As(err, &qe) || qe.Current.Version != 2 || qe.Current.AmountCent != f.ordinary {
		t.Fatalf("cross-D stale confirmation err=%v q=%+v", err, q)
	}
	if managedOrderOf(t, s, ord.OrderNo).CurrentQuoteVersion != 2 {
		t.Fatal("stale confirmation did not commit the refresh")
	}
	if rec := managedPaymentRowOf(t, s, ord.OrderNo, trade); rec.Status != paymentStatusInvalidated {
		t.Fatalf("old trade not invalidated: %d", rec.Status)
	}
	// The new quote confirms a fresh trade at the ordinary price.
	trade3, _, q3, err := s.BeginPaymentAtQuote(ctx, tenant, ord.OrderNo, "mock", f.ordinary, 2)
	if err != nil || q3.Version != 2 || trade3 == "" || trade3 == trade {
		t.Fatalf("new confirmation = (%q,%+v,%v)", trade3, q3, err)
	}
	if rec := managedPaymentRowOf(t, s, ord.OrderNo, trade3); rec.QuoteVersion != 2 || rec.AmountCent != f.ordinary {
		t.Fatalf("new trade row=%+v", rec)
	}
}

func Test6b1BeginPaymentLegacyWrapperRejectsManaged(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	if _, _, err := s.BeginPaymentTx(context.Background(), ord.TenantID, ord.OrderNo, "mock", quoteTestSeckill); err == nil {
		t.Fatal("legacy BeginPaymentTx bypassed managed confirmation")
	}
	if n := countRows(t, s, "payment_records", ord.OrderNo); n != 0 {
		t.Fatalf("legacy wrapper allocated %d trades", n)
	}
}

func Test6b1BeginPaymentLegacyOrdinaryValidatesAmountProvider(t *testing.T) {
	s := ownedManagedStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	snapshotStock(t, s, 113)
	ord := createTestOrder(t, s, ctx, testTenantA, "6b1-ordinary", 113, 1)
	if _, _, err := s.BeginPaymentTx(ctx, testTenantA, ord.OrderNo, "mock", ord.AmountCent+1); err == nil {
		t.Fatal("ordinary begin accepted a mismatched amount")
	}
	no, reused, err := s.BeginPaymentTx(ctx, testTenantA, ord.OrderNo, "mock", ord.AmountCent)
	if err != nil || reused || no == "" {
		t.Fatalf("ordinary begin = (%q,%v,%v)", no, reused, err)
	}
	if _, _, err := s.BeginPaymentTx(ctx, testTenantA, ord.OrderNo, "stripe", ord.AmountCent); err == nil {
		t.Fatal("ordinary begin reused another provider's in-flight trade")
	}
}

// ---------------------------------------------------------------------------
// gRPC wire shape

func Test6b1QuoteChangedGRPCShape(t *testing.T) {
	q := Quote{Version: 2, Phase: quotePhaseOrdinary, AmountCent: 100,
		DiscountDeadline: time.UnixMilli(1796000000000), PaymentDeadline: time.UnixMilli(1796000000000 + 1800000)}
	err := toQuoteGRPCError(newQuoteChanged(q))
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.FailedPrecondition {
		t.Fatalf("code=%v err=%v", st.Code(), err)
	}
	if len(st.Details()) != 2 {
		t.Fatalf("details=%v want exactly 2", st.Details())
	}
	var info *errdetails.ErrorInfo
	var gotQuote *mallv1.OrderQuote
	for _, d := range st.Details() {
		switch v := d.(type) {
		case *errdetails.ErrorInfo:
			info = v
		case *mallv1.OrderQuote:
			gotQuote = v
		}
	}
	if info == nil || info.GetReason() != "MALL_30009" || info.GetDomain() != "mall" || info.GetMetadata()["retryable"] != "true" {
		t.Fatalf("ErrorInfo=%+v", info)
	}
	if gotQuote == nil || gotQuote.GetVersion() != 2 || gotQuote.GetPhase() != quotePhaseOrdinary || gotQuote.GetAmountCent() != 100 {
		t.Fatalf("typed quote=%+v", gotQuote)
	}
	if _, _, ok := mallerr.FromGRPC(err); !ok {
		t.Fatal("generic carrier lost MALL_30009")
	}
	// Generic errors keep the ordinary mallerr mapping.
	generic := toQuoteGRPCError(mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在"))
	if st, _ := status.FromError(generic); st.Code() != codes.NotFound {
		t.Fatalf("generic mapping code=%v", st.Code())
	}
}

// ---------------------------------------------------------------------------
// Expiry / refunds

func Test6b1SeckillStateReturnsFreshManagedQuote(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	s.now = func() time.Time { return time.UnixMilli(f.deadline()) }
	exists, status, reason, kind, err := s.SeckillOrderState(context.Background(), ord.OrderNo)
	if err != nil || !exists || status != "created" || reason != "" || kind != orderKindSeckill {
		t.Fatalf("state = (%v,%s,%q,%d,%v)", exists, status, reason, kind, err)
	}
	if managedOrderOf(t, s, ord.OrderNo).CurrentQuoteVersion != 2 {
		t.Fatal("state RPC did not refresh the managed quote")
	}
}

// ---------------------------------------------------------------------------
// Runtime switch / startup validation

func Test6b1ParseManagedQuotesFlag(t *testing.T) {
	for value, want := range map[string]bool{"": false, "off": false, "on": true} {
		got, err := parseManagedQuotesFlag(value)
		if err != nil || got != want {
			t.Fatalf("parse(%q)=(%v,%v) want (%v,nil)", value, got, err, want)
		}
	}
	for _, bad := range []string{"true", "1", "ON", "yes", " off"} {
		if _, err := parseManagedQuotesFlag(bad); err == nil {
			t.Fatalf("parse(%q) accepted an illegal value", bad)
		}
	}
}

func Test6b1InitializeManagedQuotesStartup(t *testing.T) {
	s := ownedManagedStore(t)
	ctx := context.Background()
	// A fresh complete layout with no managed rows may stay off.
	if err := s.initializeManagedQuotes(ctx, false, "legacy"); err != nil {
		t.Fatalf("off on clean complete layout rejected: %v", err)
	}
	if s.managedQuotes {
		t.Fatal("off enabled the managed switch")
	}
	// On requires rocketmq transport and a fully valid quote schema.
	if err := s.initializeManagedQuotes(ctx, true, "legacy"); err == nil {
		t.Fatal("on without rocketmq transport accepted")
	}
	if s.managedQuotes {
		t.Fatal("rejected on left the switch enabled")
	}
	if err := s.initializeManagedQuotes(ctx, true, "rocketmq"); err != nil {
		t.Fatalf("on with rocketmq+valid schema rejected: %v", err)
	}
	if !s.managedQuotes || !s.rocketMQTasks {
		t.Fatal("on did not enable both switches")
	}
	// An incomplete schema rejects on before any managed path can run.
	bad := ownedManagedStore(t)
	bad.managedQuotes, bad.rocketMQTasks = false, false
	if err := bad.db.Exec("ALTER TABLE mall_order_quotes DROP INDEX idx_payment_deadline").Error; err != nil {
		t.Fatal(err)
	}
	if err := bad.initializeManagedQuotes(ctx, true, "rocketmq"); err == nil {
		t.Fatal("on accepted an incomplete quote schema")
	}
}

func Test6b1InitializeManagedQuotesOffWithMarkersFails(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	createPromotionOrder(t, s, f)
	// Managed rows exist; a flag-off process must fail startup instead of
	// processing them through legacy payment/timeout semantics.
	off := &Store{db: s.db}
	if err := off.initializeManagedQuotes(context.Background(), false, "rocketmq"); err == nil {
		t.Fatal("off with existing managed rows started silently")
	}
}

// ---------------------------------------------------------------------------
// Managed CreateSeckillOrder RPC

func Test6b1CreateSeckillOrderRPCPolicy(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	D := time.UnixMilli(f.deadline())
	s.now = func() time.Time { return D.Add(-time.Minute) }
	server, client, ctx := managedRPCFixture(t, s)

	voucher := genOrderNo()
	f.vouchers = append(f.vouchers, voucher)
	managed := &mallv1.CreateSeckillOrderReq{
		TenantId: 920601, Voucher: voucher, GoodsId: f.goodsID, PriceCent: f.seckill,
		FaceValueCent: f.face, BonusCent: f.bonus, ItemType: int32(f.itemType),
		PolicyVersion: 2, EventId: "seckill.reservation:" + voucher, ActivityId: f.activityID,
		AllocationId: f.allocationID, PromotionVersion: 1, AcceptedAtMs: f.start.Add(time.Minute).UnixMilli(),
		StartAtMs: f.start.UnixMilli(), EndAtMs: f.end.UnixMilli(), OrdinaryPriceCent: f.ordinary,
	}
	// Unauthenticated managed creation is rejected before SQL.
	if _, err := client.CreateSeckillOrder(context.Background(), managed); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unauth managed create=%v", err)
	}
	ord, err := client.CreateSeckillOrder(ctx, managed)
	if err != nil || ord.GetOrderNo() != voucher || ord.GetQuote() == nil || ord.GetQuote().GetVersion() != 1 {
		t.Fatalf("managed create=%+v %v", ord, err)
	}
	if _, err := client.CreateSeckillOrder(ctx, managed); err != nil {
		t.Fatalf("managed replay=%v", err)
	}
	if n := quoteRowCount(t, s, voucher); n != 1 {
		t.Fatalf("replay wrote %d quotes", n)
	}
	// Managed fields mixed into a legacy policy are rejected.
	mixed := proto.Clone(managed).(*mallv1.CreateSeckillOrderReq)
	mixed.PolicyVersion = 1
	if _, err := client.CreateSeckillOrder(ctx, mixed); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("mixed legacy/managed=%v", err)
	}
	// Unknown policy is rejected.
	bad := proto.Clone(managed).(*mallv1.CreateSeckillOrderReq)
	bad.PolicyVersion = 3
	if _, err := client.CreateSeckillOrder(ctx, bad); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("policy 3=%v", err)
	}
	_ = server
}

func managedRPCFixture(t *testing.T, s *Store) (*orderServer, mallv1.OrderServiceClient, context.Context) {
	t.Helper()
	server := grpc.NewServer()
	mallv1.RegisterOrderServiceServer(server, newOrderServer(s, task5TestToken))
	listener := bufconn.Listen(1024 * 1024)
	go server.Serve(listener)
	t.Cleanup(func() { server.Stop(); listener.Close() })
	conn, err := grpc.NewClient("passthrough:///task6b1", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ctx := metadata.AppendToOutgoingContext(context.Background(), controlplane.MetadataKey, task5TestToken)
	return newOrderServer(s, task5TestToken), mallv1.NewOrderServiceClient(conn), ctx
}

// Test6b1PaymentClockReadAfterLockWait pins the business-clock re-read: while a
// payment request waits for the goods lock, the clock crosses D. The adjudication
// must use the post-wait instant, so the stale v1 confirmation is rejected with
// the freshly repriced ordinary quote and no trade is allocated.
func Test6b1PaymentClockReadAfterLockWait(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	D := time.UnixMilli(f.deadline())

	other := ownedManagedStore(t)
	other.managedQuotes, other.rocketMQTasks = true, true
	started := make(chan struct{})
	var once sync.Once
	if err := other.db.Callback().Query().Before("gorm:query").Register("task6b1-goods-attempt", func(tx *gorm.DB) {
		if tx.Statement.Table == "goods" {
			once.Do(func() { close(started) })
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.db.Callback().Query().Remove("task6b1-goods-attempt") })

	// The clock returns pre-D until the lock waiter is released, then D.
	var crossed atomic.Bool
	other.now = func() time.Time {
		if crossed.Load() {
			return D
		}
		return D.Add(-time.Minute)
	}

	tx := s.db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	if _, err := mallsale.LockGoods(tx, []uint64{f.goodsID}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	type result struct {
		trade string
		q     *Quote
		err   error
	}
	done := make(chan result, 1)
	go func() {
		trade, _, q, err := other.BeginPaymentAtQuote(context.Background(), ord.TenantID, ord.OrderNo, "mock", quoteTestSeckill, 1)
		done <- result{trade, q, err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		tx.Rollback()
		t.Fatal("payment never attempted the goods lock")
	}
	crossed.Store(true)
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-done:
		var qe *QuoteChangedError
		if !errors.As(out.err, &qe) || qe.Current.Version != 2 || qe.Current.Phase != quotePhaseOrdinary {
			t.Fatalf("post-wait clock not used: trade=%q q=%+v err=%v", out.trade, out.q, out.err)
		}
		if out.trade != "" {
			t.Fatalf("stale confirmation allocated a trade after the lock wait: %q", out.trade)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("payment did not finish")
	}
	if n := countRows(t, s, "payment_records", ord.OrderNo); n != 0 {
		t.Fatalf("cross-D lock-wait payment wrote %d payment rows", n)
	}
}

// Test6b1LegacyPathsNeverQueryQuoteColumns proves the old-schema compatibility:
// on a layout without the additive columns, legacy reads never reference them
// (the capability probe caches "old schema" and skips the managed projection).
func Test6b1LegacyPathsNeverQueryQuoteColumns(t *testing.T) {
	s := ownedManagedStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	snapshotStock(t, s, 113)
	ord := createTestOrder(t, s, ctx, testTenantA, "6b1-old-schema", 113, 1)

	// Simulate the old layout for the read-side capability: the cached probe says
	// "no quote columns", so the managed SELECT must never run.
	s.quoteMu.Lock()
	s.quoteLayout = 1
	s.quoteMu.Unlock()
	legacy := &Store{db: s.db, quoteLayout: 1}
	got, err := legacy.GetOrder(ctx, testTenantA, ord.OrderNo)
	if err != nil || got.OrderNo != ord.OrderNo || got.Quote != nil {
		t.Fatalf("legacy GetOrder=%+v err=%v", got, err)
	}
	page, err := legacy.ListOrders(ctx, testTenantA, PageReq{PageSize: 10})
	if err != nil || len(page.Orders) != 1 || page.Orders[0].Quote != nil {
		t.Fatalf("legacy ListOrders=%+v err=%v", page, err)
	}
	if _, _, err := legacy.BeginPaymentTx(ctx, testTenantA, ord.OrderNo, "mock", ord.AmountCent); err != nil {
		t.Fatalf("legacy BeginPaymentTx on old layout: %v", err)
	}
	if _, _, _, _, err := legacy.SeckillOrderState(ctx, ord.OrderNo); err != nil {
		t.Fatalf("legacy SeckillOrderState on old layout: %v", err)
	}
}

// Test6b1BeginPaymentAtQuoteLegacyOrdinary pins that the unified entry keeps
// pre-managed ordinary orders working (expected version 0, no quote).
func Test6b1BeginPaymentAtQuoteLegacyOrdinary(t *testing.T) {
	s := ownedManagedStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantA)
	snapshotStock(t, s, 113)
	ord := createTestOrder(t, s, ctx, testTenantA, "6b1-bpaq-legacy", 113, 1)
	trade, reused, q, err := s.BeginPaymentAtQuote(ctx, testTenantA, ord.OrderNo, "mock", ord.AmountCent, 0)
	if err != nil || reused || trade == "" || q != nil {
		t.Fatalf("legacy ordinary BeginPaymentAtQuote=(%q,%v,%+v,%v)", trade, reused, q, err)
	}
	if _, _, _, err := s.BeginPaymentAtQuote(ctx, testTenantA, ord.OrderNo, "mock", ord.AmountCent+1, 0); err == nil {
		t.Fatal("legacy ordinary BeginPaymentAtQuote accepted a mismatched amount")
	}
}

// Test6b1ManagedOriginMarkerWithoutVersionRejected covers a kind3 order whose
// current version was damaged to 0 but whose immutable origin remains: it is
// still a managed marker and must never be handed to legacy payment.
func Test6b1ManagedOriginMarkerWithoutVersionRejected(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	if err := s.db.Exec("UPDATE mall_orders SET current_quote_version=0 WHERE order_no=?", ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	off := &Store{db: s.db, quoteLayout: 2}
	ctx := context.Background()
	if _, err := off.GetOrder(ctx, ord.TenantID, ord.OrderNo); err == nil {
		t.Fatal("origin-only managed marker served through legacy GetOrder")
	}
	if _, _, err := off.BeginPaymentTx(ctx, ord.TenantID, ord.OrderNo, "mock", f.seckill); err == nil {
		t.Fatal("origin-only managed marker paid through legacy BeginPaymentTx")
	}
}

// Test6b1UnsafeCallbackCommitsRefresh pins the ordering: an unsafe success
// callback still commits the necessary quote refresh (invalidating the old
// trade) before returning the retryable provider-refund-required error.
func Test6b1UnsafeCallbackCommitsRefresh(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	insertManagedPayment(t, s, ord.OrderNo, "old-cb", paymentStatusCreated, 1, quoteTestSeckill)
	s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(time.Minute) }
	err := s.MarkPaidTx(context.Background(), Callback{OrderNo: ord.OrderNo, Provider: "mock", TradeNo: "old-cb", Paid: true, AmountCent: quoteTestSeckill, TenantID: ord.TenantID})
	var me *mallerr.Error
	if !errors.As(err, &me) || me.Code != mallerr.CodeUpstreamUnavailable {
		t.Fatalf("err=%v", err)
	}
	// The refresh crossed D and committed: new version + old trade invalidated.
	if v := managedOrderOf(t, s, ord.OrderNo).CurrentQuoteVersion; v != 2 {
		t.Fatalf("refresh not committed before error: current version=%d", v)
	}
	if rec := managedPaymentRowOf(t, s, ord.OrderNo, "old-cb"); rec.Status != paymentStatusInvalidated {
		t.Fatalf("old trade not invalidated by committed refresh: %d", rec.Status)
	}
	if row := managedOrderOf(t, s, ord.OrderNo); row.Status == orderStatusPaid {
		t.Fatal("unsafe callback paid the order")
	}
}

// ---------------------------------------------------------------------------
// Fix round 1 (C1/I1/M3): old-schema unified entry, origin-only list markers,
// and ordinary order numbers whose random suffix is 000000.

// insertBareOrdinaryOrder inserts a minimal kind2 ordinary order (plus one line)
// with a caller-chosen order_no, so the 000000-suffix and old-schema paths can be
// exercised without genOrderNo's randomness.
func insertBareOrdinaryOrder(t *testing.T, s *Store, tenant uint64, no string, amount int64, createdAt time.Time) {
	t.Helper()
	if err := s.db.Exec("INSERT INTO mall_orders (order_no,tenant_id,status,amount_cent,idem_key,kind,created_at,updated_at) VALUES (?,?,1,?,?,2,?,?)",
		no, tenant, amount, "6b1fix1:"+no, createdAt, createdAt).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("INSERT INTO mall_order_items (order_id,order_no,line_no,type,goods_id,qty,price_snapshot_cent,face_value_cent,bonus_cent,ref_plan_id,created_at) SELECT id,order_no,1,1,113,1,?,0,0,0,? FROM mall_orders WHERE order_no=?",
		amount, createdAt, no).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"payment_records", "fulfillment_tasks", "mall_order_items", "mall_orders"} {
			if err := s.db.Exec("DELETE FROM "+table+" WHERE order_no=?", no).Error; err != nil {
				t.Error(err)
			}
		}
	})
}

// Test6b1Fix1OldSchemaUnifiedBeginPayment pins C1: on a pre-migration layout the
// unified entry (store method and orderServer.BeginPayment RPC) must route an
// ordinary order to the original legacy BeginPaymentTx, not 404 it.
func Test6b1Fix1OldSchemaUnifiedBeginPayment(t *testing.T) {
	s := ownedManagedStore(t)
	ctx := context.Background()
	no := "M20261118123456000001"
	insertBareOrdinaryOrder(t, s, testTenantA, no, 100, quoteTestBase)

	old := &Store{db: s.db, quoteLayout: 1} // capability cache: pre-migration layout
	trade, reused, q, err := old.BeginPaymentAtQuote(ctx, testTenantA, no, "mock", 100, 0)
	if err != nil || reused || trade == "" || q != nil {
		t.Fatalf("old-schema BeginPaymentAtQuote=(%q,%v,%+v,%v)", trade, reused, q, err)
	}
	if n := countRows(t, s, "payment_records", no); n != 1 {
		t.Fatalf("old-schema unified entry wrote %d payment rows", n)
	}

	// Unified RPC entry: orderServer.BeginPayment must also work on the old layout.
	_, client, rpcCtx := managedRPCFixture(t, old)
	reply, err := client.BeginPayment(rpcCtx, &mallv1.BeginPaymentReq{TenantId: testTenantA, OrderNo: no, Provider: "mock", AmountCent: 100})
	if err != nil || reply.GetTradeNo() == "" {
		t.Fatalf("old-schema RPC BeginPayment=%+v %v", reply, err)
	}
}

func Test6b1Fix1BeginPaymentUnknownAndOtherTenant404(t *testing.T) {
	s := ownedManagedStore(t)
	ctx := context.Background()
	no := "M20261118123456000002"
	insertBareOrdinaryOrder(t, s, testTenantA, no, 100, quoteTestBase)

	if _, _, _, err := s.BeginPaymentAtQuote(ctx, testTenantA, "M20261118123456000099", "mock", 100, 0); err == nil {
		t.Fatal("unknown order accepted")
	} else {
		assertMallCode(t, err, mallerr.CodeOrderNotFound)
	}
	if _, _, _, err := s.BeginPaymentAtQuote(ctx, testTenantB, no, "mock", 100, 0); err == nil {
		t.Fatal("other-tenant order accepted")
	} else {
		assertMallCode(t, err, mallerr.CodeOrderNotFound)
	}
}

// Test6b1Fix1OrdinaryZeroSuffixOldAndComplete pins M3: an ordinary order whose
// random suffix is 000000 is a valid legacy order number and must not be gated by
// the seckill voucher format on either layout.
func Test6b1Fix1OrdinaryZeroSuffixOldAndComplete(t *testing.T) {
	s := ownedManagedStore(t)
	ctx := context.Background()
	no := "M20261118123456000000" // v[15:] == "000000"
	insertBareOrdinaryOrder(t, s, testTenantA, no, 100, quoteTestBase)

	trade, _, q, err := s.BeginPaymentAtQuote(ctx, testTenantA, no, "mock", 100, 0)
	if err != nil || trade == "" || q != nil {
		t.Fatalf("complete-layout 000000 BeginPaymentAtQuote=(%q,%+v,%v)", trade, q, err)
	}
	old := &Store{db: s.db, quoteLayout: 1}
	trade2, _, _, err := old.BeginPaymentAtQuote(ctx, testTenantA, no, "mock", 100, 0)
	if err != nil || trade2 == "" {
		t.Fatalf("old-layout 000000 BeginPaymentAtQuote=(%q,%v)", trade2, err)
	}
}

// Test6b1Fix1ListOriginOnlyMarkerRefuses pins I1: a kind3 order whose version was
// damaged to 0 but whose immutable origin survives must not be listed as legacy
// (quote=null/stale); the listing refuses like the single-order read.
func Test6b1Fix1ListOriginOnlyMarkerRefuses(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)

	page, err := s.ListOrders(context.Background(), ord.TenantID, PageReq{PageSize: 10})
	if err != nil || len(page.Orders) != 1 || page.Orders[0].Quote == nil {
		t.Fatalf("valid managed listing=%+v err=%v", page, err)
	}
	if err := s.db.Exec("UPDATE mall_orders SET current_quote_version=0 WHERE order_no=?", ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListOrders(context.Background(), ord.TenantID, PageReq{PageSize: 10}); err == nil {
		t.Fatal("origin-only marker listed through the legacy projection")
	}
}

func Test6b1Fix1ListOriginOnlyFlagOffRefuses(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	if err := s.db.Exec("UPDATE mall_orders SET current_quote_version=0 WHERE order_no=?", ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	off := &Store{db: s.db, quoteLayout: 2}
	if _, err := off.ListOrders(context.Background(), ord.TenantID, PageReq{PageSize: 10}); err == nil {
		t.Fatal("flag-off origin-only marker listed")
	}
}

// Test6b1Fix1ListMixedManagedAndOrdinaryPagination pins the per-candidate marker
// decision across pages (managed and ordinary mixed), then the same listing after
// the managed version is damaged (refuses).
func Test6b1Fix1ListMixedManagedAndOrdinaryPagination(t *testing.T) {
	s := ownedManagedStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	tenant := ord.TenantID
	base := time.UnixMilli(f.deadline()).Add(-time.Hour)
	if err := s.db.Exec("UPDATE mall_orders SET created_at=? WHERE order_no=?", base.Add(2*time.Minute), ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	ordinary := "M20261118123456000003"
	insertBareOrdinaryOrder(t, s, tenant, ordinary, 100, base.Add(time.Minute))

	page1, err := s.ListOrders(context.Background(), tenant, PageReq{PageSize: 1})
	if err != nil || len(page1.Orders) != 1 || !page1.HasMore || page1.NextCursor == "" {
		t.Fatalf("page1=%+v err=%v", page1, err)
	}
	if page1.Orders[0].OrderNo != ord.OrderNo || page1.Orders[0].Quote == nil {
		t.Fatalf("page1 candidate=%s quote=%+v", page1.Orders[0].OrderNo, page1.Orders[0].Quote)
	}
	page2, err := s.ListOrders(context.Background(), tenant, PageReq{PageSize: 1, Cursor: page1.NextCursor})
	if err != nil || len(page2.Orders) != 1 || page2.HasMore || page2.NextCursor != "" {
		t.Fatalf("page2=%+v err=%v", page2, err)
	}
	if page2.Orders[0].OrderNo != ordinary || page2.Orders[0].Quote != nil {
		t.Fatalf("page2 candidate=%s quote=%+v", page2.Orders[0].OrderNo, page2.Orders[0].Quote)
	}
	// After corrupting the managed version (origin intact) the mixed listing must
	// refuse instead of returning the damaged candidate as legacy.
	if err := s.db.Exec("UPDATE mall_orders SET current_quote_version=0 WHERE order_no=?", ord.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListOrders(context.Background(), tenant, PageReq{PageSize: 10}); err == nil {
		t.Fatal("mixed listing after corruption returned a legacy row")
	}
}

// ---------------------------------------------------------------------------
// Sanity: legacy kind3 expiry branch unchanged in the complete layout.

func Test6b1LegacySeckillExpiryStillUses15Minutes(t *testing.T) {
	s := ownedManagedStore(t)
	g := goodsRow{Type: typeGeneral, CategoryID: 1, Name: "task6b1-legacy", Stock: 17, Limited: 1, OnSale: 1}
	if err := s.db.Create(&g).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.db.Exec("DELETE FROM goods WHERE id=?", g.ID) })
	v := ownedSeckillVoucher(t, s)
	if _, err := s.CreateSeckillOrder(context.Background(), seckillTestTenant, v, g.ID, 123, 0, 0, typeGeneral); err != nil {
		t.Fatal(err)
	}
	ageSeckillOrder(t, s, v, 16*time.Minute)
	expired, status, reason, err := s.ExpireSeckillOrder(context.Background(), v)
	if err != nil || !expired || status != "closed" || reason != "timeout" {
		t.Fatalf("legacy expiry = (%v,%s,%q,%v)", expired, status, reason, err)
	}
}
