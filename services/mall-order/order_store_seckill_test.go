package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

const seckillTestTenant uint64 = 920501

// Only owned goods/orders are inserted; no activities or seeded goods are mutated.
func seckillFixture(t *testing.T) (*Store, uint64) {
	t.Helper()
	s := openOrderTestStore(t)
	g := goodsRow{Type: typeGeneral, CategoryID: 1, Name: "task5-owned", Stock: 17, Limited: 1, OnSale: 1}
	if err := s.db.Create(&g).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.db.Exec("DELETE FROM goods WHERE id = ?", g.ID).Error; err != nil {
			t.Error(err)
		}
	})
	return s, g.ID
}

func ownedSeckillVoucher(t *testing.T, s *Store) string {
	t.Helper()
	v := genOrderNo()
	t.Cleanup(func() {
		for _, table := range []string{"fulfillment_tasks", "payment_records", "mall_order_items", "mall_orders"} {
			if err := s.db.Exec("DELETE FROM "+table+" WHERE order_no = ?", v).Error; err != nil {
				t.Error(err)
			}
		}
	})
	return v
}

func createSeckillFixtureOrder(t *testing.T, s *Store, g uint64) *Order {
	t.Helper()
	o, err := s.CreateSeckillOrder(context.Background(), seckillTestTenant, ownedSeckillVoucher(t, s), g, 123, 456, 7, 1)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func ageSeckillOrder(t *testing.T, s *Store, no string, age time.Duration) {
	t.Helper()
	if err := s.db.Exec("UPDATE mall_orders SET created_at = ? WHERE order_no = ?", time.Now().Add(-age), no).Error; err != nil {
		t.Fatal(err)
	}
}

func TestCreateSeckillOrderWritesKind3WithoutTouchingGoodsStock(t *testing.T) {
	s, g := seckillFixture(t)
	before := stockOf(t, s, g)
	o := createSeckillFixtureOrder(t, s, g)
	if o.Kind != 3 || o.AmountCent != 123 || o.IdemKey != "seckill:"+o.OrderNo || o.Status != "created" {
		t.Fatalf("order=%+v", o)
	}
	var items []orderItemRow
	if err := s.db.Where("order_no = ?", o.OrderNo).Find(&items).Error; err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("items=%+v", items)
	}
	i := items[0]
	if i.OrderID != o.ID || i.LineNo != 1 || i.Type != 1 || i.GoodsID != g || i.Qty != 1 || i.PriceSnapshotCent != 123 || i.FaceValueCent != 456 || i.BonusCent != 7 || i.RefPlanID != 0 {
		t.Fatalf("snapshot=%+v", i)
	}
	for _, tc := range []struct {
		name        string
		face, bonus int64
		item        int8
	}{
		{"zero-face-bonus-ship", 0, 0, 1}, {"max-credit", 99999999999998, 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, err := s.CreateSeckillOrder(context.Background(), seckillTestTenant, ownedSeckillVoucher(t, s), g, 1, tc.face, tc.bonus, tc.item)
			if err != nil || o.AmountCent != 1 || o.Items[0].Type != tc.item || o.Items[0].FaceValueCent != tc.face || o.Items[0].BonusCent != tc.bonus {
				t.Fatalf("boundary=%+v %v", o, err)
			}
		})
	}
	if got := stockOf(t, s, g); got != before {
		t.Fatalf("stock=%d want %d", got, before)
	}
}

func TestCreateSeckillOrderIsIdempotentByVoucher(t *testing.T) {
	s, g := seckillFixture(t)
	o := createSeckillFixtureOrder(t, s, g)
	replay, err := s.CreateSeckillOrder(context.Background(), seckillTestTenant, o.OrderNo, g, 123, 456, 7, 1)
	if err != nil || replay.OrderNo != o.OrderNo || replay.ID != o.ID || !replay.CreatedAt.Equal(o.CreatedAt) {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	for _, table := range []string{"mall_orders", "mall_order_items"} {
		var n int64
		if err := s.db.Table(table).Where("order_no = ?", o.OrderNo).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("%s count=%d", table, n)
		}
	}
}

func TestCreateSeckillOrderRejectsChangedImmutableSnapshot(t *testing.T) {
	s, g := seckillFixture(t)
	o := createSeckillFixtureOrder(t, s, g)
	for _, tc := range []struct {
		name               string
		tenant, goods      uint64
		price, face, bonus int64
		item               int8
	}{
		{"owner", seckillTestTenant + 1, g, 123, 456, 7, 1}, {"goods", seckillTestTenant, g + 1, 123, 456, 7, 1},
		{"price", seckillTestTenant, g, 124, 456, 7, 1}, {"face", seckillTestTenant, g, 123, 457, 7, 1},
		{"bonus", seckillTestTenant, g, 123, 456, 8, 1}, {"type", seckillTestTenant, g, 123, 456, 7, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.CreateSeckillOrder(context.Background(), tc.tenant, o.OrderNo, tc.goods, tc.price, tc.face, tc.bonus, tc.item)
			assertMallCode(t, err, mallerr.CodeIdempotencyConflict)
		})
	}
	for _, tc := range []struct {
		name, query string
		value       any
		restore     any
	}{
		{"kind", "UPDATE mall_orders SET kind = ? WHERE order_no = ?", 1, 3},
		{"amount", "UPDATE mall_orders SET amount_cent = ? WHERE order_no = ?", 124, 123},
		{"idem", "UPDATE mall_orders SET idem_key = ? WHERE order_no = ?", "other", "seckill:" + o.OrderNo},
		{"qty", "UPDATE mall_order_items SET qty = ? WHERE order_no = ?", 2, 1},
		{"line", "UPDATE mall_order_items SET line_no = ? WHERE order_no = ?", 2, 1},
		{"plan", "UPDATE mall_order_items SET ref_plan_id = ? WHERE order_no = ?", 9, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.db.Exec(tc.query, tc.value, o.OrderNo).Error; err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := s.db.Exec(tc.query, tc.restore, o.OrderNo).Error; err != nil {
					t.Error(err)
				}
			}()
			_, err := s.CreateSeckillOrder(context.Background(), seckillTestTenant, o.OrderNo, g, 123, 456, 7, 1)
			assertMallCode(t, err, mallerr.CodeIdempotencyConflict)
		})
	}
	if got := stockOf(t, s, g); got != 17 {
		t.Fatalf("stock=%d", got)
	}
}

func TestOrdinaryOrdersRejectReservedSeckillIdempotencyBeforeSQL(t *testing.T) {
	for _, key := range []string{"seckill:", "seckill:M20261128123456000001", "seckill:reserved", "SECKILL:M20261128123456000001", "Seckill:reserved", "sEcKiLl:", "SECKILL:M20261128123456000001 "} {
		for _, kind := range []string{"cart", "recharge"} {
			t.Run(kind+"/"+key, func(t *testing.T) {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("reserved idempotency reached SQL: %v", r)
					}
				}()
				var order *Order
				var err error
				if kind == "cart" {
					order, err = (&Store{}).CreateCartOrder(context.Background(), seckillTestTenant, key, []Line{{GoodsID: 9113, Qty: 1}})
				} else {
					order, err = (&Store{}).CreateRechargeOrder(context.Background(), seckillTestTenant, 9113, key)
				}
				assertMallCode(t, err, mallerr.CodeInvalidParam)
				if order != nil {
					t.Fatal("reserved key returned an ordinary order")
				}
			})
		}
	}
}

// This fixture is a disposable owned schema, never the running market database.
func deliveryOrderStore(t *testing.T) *Store {
	t.Helper()
	cfg, err := mysqldrv.ParseDSN(testDSN(t))
	if err != nil {
		t.Fatal("invalid delivery test DSN")
	}
	cfg.DBName = ""
	cfg.MultiStatements = true
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "market_delivery_" + hex.EncodeToString(suffix[:])
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + name + "`"); err != nil {
			t.Error(err)
		}
	})
	ddl, err := os.ReadFile(filepath.Join("..", "..", "docs", "spec", "db-schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(ddl)
	for _, identifier := range []string{"CREATE DATABASE IF NOT EXISTS `market`", "USE `market`"} {
		if strings.Count(text, identifier) != 1 {
			t.Fatal("ambiguous delivery schema identifier")
		}
		text = strings.Replace(text, identifier, strings.Replace(identifier, "`market`", "`"+name+"`", 1), 1)
	}
	if _, err := admin.Exec(text); err != nil {
		t.Fatal(err)
	}
	cfg.DBName = name
	s, err := OpenStore(cfg.FormatDSN())
	if err != nil {
		t.Fatal("open owned delivery schema")
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOrdinaryIdempotencyUnicodeCollationReservesOnlyInternalNamespace(t *testing.T) {
	s := deliveryOrderStore(t)
	ctx := context.Background()
	for _, key := range []string{"séckill:M20261128123456000001", "ＳＥＣＫＩＬＬ：M20261128123456000001", "ſeckill:reserved", "séckill:reserved", "se\x00ckill:reserved", "se\x01ckill:reserved", "se\x7fckill:reserved", "seckiłł:reserved"} {
		t.Run(key, func(t *testing.T) {
			for _, kind := range []string{"cart", "recharge"} {
				var order *Order
				var err error
				if kind == "cart" {
					order, err = s.CreateCartOrder(ctx, seckillTestTenant, key, []Line{{GoodsID: 9999, Qty: 1}})
				} else {
					order, err = s.CreateRechargeOrder(ctx, seckillTestTenant, 9999, key)
				}
				assertMallCode(t, err, mallerr.CodeInvalidParam)
				if order != nil {
					t.Fatal("collation-equivalent internal key returned order")
				}
			}
		})
	}
	for _, key := range []string{"购买-订单", "普通:é", "用户自定义"} {
		if err := s.validateOrdinaryIdempotencyKey(ctx, key); err != nil {
			t.Fatal("unrelated Unicode idempotency key rejected", key, err)
		}
	}
	for _, table := range []string{"mall_orders", "mall_order_items", "goods"} {
		var n int64
		if err := s.db.Table(table).Count(&n).Error; err != nil || n != 0 {
			t.Fatal("namespace validation performed business mutation", table, n, err)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.validateOrdinaryIdempotencyKey(cancelled, "购买-订单"); err == nil {
		t.Fatal("failed Unicode collation lookup must fail closed")
	}
	if order, err := s.CreateCartOrder(cancelled, seckillTestTenant, "购买-订单", []Line{{GoodsID: 9999, Qty: 1}}); err == nil || order != nil {
		t.Fatal("SQL failure permitted cart creation", order, err)
	}
	if order, err := s.CreateRechargeOrder(cancelled, seckillTestTenant, 9999, "购买-订单"); err == nil || order != nil {
		t.Fatal("SQL failure permitted recharge creation", order, err)
	}
	for _, table := range []string{"mall_orders", "mall_order_items", "goods"} {
		var n int64
		if err := s.db.Table(table).Count(&n).Error; err != nil || n != 0 {
			t.Fatal("failed namespace SQL performed mutation", table, n, err)
		}
	}
}

func TestOrdinaryUnicodeKeyCanCreateOwnedOrder(t *testing.T) {
	s := deliveryOrderStore(t)
	ctx := context.Background()
	g := goodsRow{Type: typeGeneral, CategoryID: 1, Name: "delivery-Unicode", PriceCent: 10, Stock: 2, Limited: 1, OnSale: 1}
	if err := s.db.Create(&g).Error; err != nil {
		t.Fatal(err)
	}
	order, err := s.CreateCartOrder(ctx, seckillTestTenant, "购买-订单", []Line{{GoodsID: g.ID, Qty: 1}})
	if err != nil || order == nil || order.Kind != 2 || order.IdemKey != "购买-订单" {
		t.Fatal("ordinary Unicode key no longer supported", order, err)
	}
	if stockOf(t, s, g.ID) != 1 {
		t.Fatal("ordinary Unicode order has wrong stock deduction")
	}
}

func TestResolveOrdinaryIdempotencyRejectsLegacySeckillOrder(t *testing.T) {
	s := deliveryOrderStore(t)
	g := goodsRow{Type: typeGeneral, CategoryID: 1, Name: "delivery-owned", Stock: 17, Limited: 1, OnSale: 1}
	if err := s.db.Create(&g).Error; err != nil {
		t.Fatal(err)
	}
	voucher := "M20261128123456000001"
	order, err := s.CreateSeckillOrder(context.Background(), seckillTestTenant, voucher, g.ID, 123, 0, 0, typeGeneral)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a legacy caller that used this internal key before prefix reservation.
	got, err := s.resolveIdempotent(context.Background(), seckillTestTenant, order.IdemKey, []Line{{GoodsID: g.ID, Qty: 1}})
	assertMallCode(t, err, mallerr.CodeIdempotencyConflict)
	if got != nil || stockOf(t, s, g.ID) != 17 {
		t.Fatal("legacy resolution leaked a kind3 order or mutated stock")
	}
	var orders, items int64
	if err := s.db.Table("mall_orders").Count(&orders).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Table("mall_order_items").Count(&items).Error; err != nil {
		t.Fatal(err)
	}
	if orders != 1 || items != 1 {
		t.Fatal("legacy resolution modified original order", orders, items)
	}
}

func TestDeliverySeckillCreditValidationDoesNotWriteInvalidOrders(t *testing.T) {
	s := deliveryOrderStore(t)
	ctx := context.Background()
	voucher := "M20261128123456000001"
	if order, err := s.CreateSeckillOrder(ctx, seckillTestTenant, voucher, 1, 1, 0, 0, typeCredit); err == nil || order != nil {
		t.Fatal("zero fulfillment value was accepted", order, err)
	}
	for _, table := range []string{"mall_orders", "mall_order_items"} {
		var count int64
		if err := s.db.Table(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("invalid snapshot wrote rows", table, count, err)
		}
	}
	for i, tc := range []struct {
		face, bonus int64
		item        int8
	}{{0, 0, typeGeneral}, {5000, 300, typeCredit}, {0, 1, typeCredit}, {99999999999998, 1, typeCredit}} {
		v := fmt.Sprintf("M20261128123456%06d", i+1)
		order, err := s.CreateSeckillOrder(ctx, seckillTestTenant, v, 1, 1, tc.face, tc.bonus, tc.item)
		if err != nil || order == nil || order.Kind != orderKindSeckill {
			t.Fatal("valid boundary rejected", tc, order, err)
		}
	}
}

func TestCreateSeckillOrderZeroCreditRejectedBeforeSQL(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("zero credit reached SQL: %v", r)
		}
	}()
	order, err := (&Store{}).CreateSeckillOrder(context.Background(), seckillTestTenant, "M20261128123456000001", 9113, 1, 0, 0, typeCredit)
	assertMallCode(t, err, mallerr.CodeInvalidParam)
	if order != nil {
		t.Fatal("zero credit created a payable order")
	}
}

func TestSeckillPriceBoundaryPreservesZeroFaceBonus(t *testing.T) {
	for _, tc := range []struct {
		face, bonus int64
		item        int8
	}{{0, 0, typeGeneral}, {99999999999998, 1, typeCredit}} {
		if err := validateSeckillSnapshot(seckillTestTenant, "M20261127120000000001", 9113, 1, tc.face, tc.bonus, tc.item); err != nil {
			t.Fatalf("one-cent valid snapshot rejected: %v", err)
		}
	}
}

func TestCreateSeckillOrderZeroPriceRejectedBeforeSQL(t *testing.T) {
	// No SQL handle: zero must be rejected before lookup/INSERT, never mint an
	// unpayable order. Recover only turns the RED nil-DB path into an explicit failure.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("zero-price reached SQL: %v", r)
		}
	}()
	order, err := (&Store{}).CreateSeckillOrder(context.Background(), seckillTestTenant, "M20261127120000000001", 9113, 0, 0, 0, typeGeneral)
	assertMallCode(t, err, mallerr.CodeInvalidParam)
	if order != nil {
		t.Fatalf("zero-price created order: %+v", order)
	}
}

func TestCreateSeckillOrderInvalidBeforeSQL(t *testing.T) {
	valid := "M20261128123456000001"
	for _, tc := range []struct {
		name, v            string
		tenant, goods      uint64
		price, face, bonus int64
		item               int8
	}{
		{"empty", "", 1, 1, 1, 1, 1, 1}, {"shape", strings.Repeat("x", 21), 1, 1, 1, 1, 1, 1},
		{"date", "M20261328123456000001", 1, 1, 1, 1, 1, 1}, {"sequence", "M20261128123456000000", 1, 1, 1, 1, 1, 1},
		{"tenant", valid, 0, 1, 1, 1, 1, 1}, {"goods", valid, 1, 0, 1, 1, 1, 1},
		{"unsafe-id", valid, math.MaxUint64, 1, 1, 1, 1, 1}, {"unsafe-goods", valid, 1, 1 << 53, 1, 1, 1, 1},
		{"negative-price", valid, 1, 1, -1, 1, 1, 1}, {"negative-face", valid, 1, 1, 1, -1, 1, 2}, {"negative-bonus", valid, 1, 1, 1, 1, -1, 2},
		{"unsafe-price", valid, 1, 1, math.MaxInt64, 1, 1, 1}, {"credit-overflow", valid, 1, 1, 1, math.MaxInt64, 1, 2},
		{"credit-sum", valid, 1, 1, 1, 99999999999999, 1, 2},
		{"zero-type", valid, 1, 1, 1, 1, 1, 0}, {"subscription", valid, 1, 1, 1, 1, 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (&Store{}).CreateSeckillOrder(context.Background(), tc.tenant, tc.v, tc.goods, tc.price, tc.face, tc.bonus, tc.item)
			assertMallCode(t, err, mallerr.CodeInvalidParam)
		})
	}
}

func TestCreateSeckillOrderConcurrentWinnerValidated(t *testing.T) {
	for _, different := range []bool{false, true} {
		t.Run(fmt.Sprint(different), func(t *testing.T) {
			s, g := seckillFixture(t)
			v := ownedSeckillVoucher(t, s)
			// Both transactions reach INSERT only after reading absence: exercise duplicate-key reread.
			arrived := make(chan struct{}, 2)
			release := make(chan struct{})
			if err := s.db.Callback().Create().Before("gorm:create").Register("task5-insert-gate", func(tx *gorm.DB) {
				if tx.Statement.Table == "mall_orders" {
					arrived <- struct{}{}
					<-release
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.db.Callback().Create().Remove("task5-insert-gate") })
			var wg sync.WaitGroup
			results := make([]*Order, 2)
			errs := make([]error, 2)
			for n := 0; n < 2; n++ {
				wg.Add(1)
				go func(n int) {
					defer wg.Done()
					tenant := seckillTestTenant
					if different && n == 1 {
						tenant++
					}
					results[n], errs[n] = s.CreateSeckillOrder(context.Background(), tenant, v, g, 123, 456, 7, 1)
				}(n)
			}
			for n := 0; n < 2; n++ {
				select {
				case <-arrived:
				case <-time.After(5 * time.Second):
					close(release)
					wg.Wait()
					t.Fatal("insert barrier timeout")
				}
			}
			close(release)
			wg.Wait()
			successes := 0
			for n, err := range errs {
				if err == nil {
					successes++
					if results[n].OrderNo != v {
						t.Fatal(results[n])
					}
				} else {
					assertMallCode(t, err, mallerr.CodeIdempotencyConflict)
				}
			}
			want := 2
			if different {
				want = 1
			}
			if successes != want {
				t.Fatalf("successes=%d errs=%v", successes, errs)
			}
			var orders, items int64
			if err := s.db.Model(&orderRow{}).Where("order_no = ?", v).Count(&orders).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.db.Model(&orderItemRow{}).Where("order_no = ?", v).Count(&items).Error; err != nil {
				t.Fatal(err)
			}
			if orders != 1 || items != 1 || stockOf(t, s, g) != 17 {
				t.Fatalf("orders=%d items=%d", orders, items)
			}
		})
	}
}

func TestExpireSeckillOrder(t *testing.T) {
	s, g := seckillFixture(t)
	ctx := context.Background()
	o := createSeckillFixtureOrder(t, s, g)
	if expired, state, reason, err := s.ExpireSeckillOrder(ctx, o.OrderNo); err != nil || expired || state != "created" || reason != "" {
		t.Fatalf("fresh=%v %s %s %v", expired, state, reason, err)
	}
	ageSeckillOrder(t, s, o.OrderNo, 14*time.Minute+59*time.Second)
	if expired, _, _, err := s.ExpireSeckillOrder(ctx, o.OrderNo); err != nil || expired {
		t.Fatalf("before deadline=%v %v", expired, err)
	}
	ageSeckillOrder(t, s, o.OrderNo, 16*time.Minute)
	for n := 0; n < 2; n++ {
		if expired, state, reason, err := s.ExpireSeckillOrder(ctx, o.OrderNo); err != nil || !expired || state != "closed" || reason != "timeout" {
			t.Fatalf("expire=%v %s %s %v", expired, state, reason, err)
		}
	}
	var first orderRow
	if err := s.db.Where("order_no = ?", o.OrderNo).First(&first).Error; err != nil {
		t.Fatal(err)
	}
	if first.ClosedAt == nil {
		t.Fatal("closed_at absent")
	}
	for _, st := range []int8{orderStatusPaid, orderStatusFulfilled, orderStatusRefunded} {
		ord := createSeckillFixtureOrder(t, s, g)
		ageSeckillOrder(t, s, ord.OrderNo, 16*time.Minute)
		if err := s.db.Exec("UPDATE mall_orders SET status = ? WHERE order_no = ?", st, ord.OrderNo).Error; err != nil {
			t.Fatal(err)
		}
		if expired, state, _, err := s.ExpireSeckillOrder(ctx, ord.OrderNo); err != nil || expired || state != statusName(st) {
			t.Fatalf("terminal=%v %s %v", expired, state, err)
		}
	}
	missing := ownedSeckillVoucher(t, s)
	if expired, state, reason, err := s.ExpireSeckillOrder(ctx, missing); err != nil || expired || state != "" || reason != "" {
		t.Fatalf("missing=%v %s %s %v", expired, state, reason, err)
	}
	if stockOf(t, s, g) != 17 {
		t.Fatal("expiry touched goods.stock")
	}
}

func TestExpireSeckillOrderRejectsKind1(t *testing.T) {
	s, g := seckillFixture(t)
	o := createSeckillFixtureOrder(t, s, g)
	ageSeckillOrder(t, s, o.OrderNo, 31*time.Minute)
	if err := s.db.Exec("UPDATE mall_orders SET kind = 1 WHERE order_no = ?", o.OrderNo).Error; err != nil {
		t.Fatal(err)
	}
	expired, _, _, err := s.ExpireSeckillOrder(context.Background(), o.OrderNo)
	assertMallCode(t, err, mallerr.CodeOrderStateInvalid)
	if expired {
		t.Fatal("kind1 expired")
	}
	state, _ := orderStatusOf(t, s, context.Background(), seckillTestTenant, o.OrderNo)
	if state != "created" || stockOf(t, s, g) != 17 {
		t.Fatal("kind1 mutated")
	}
}

func TestGetSeckillOrderStateMapsStatuses(t *testing.T) {
	s, g := seckillFixture(t)
	ctx := context.Background()
	o := createSeckillFixtureOrder(t, s, g)
	for _, st := range []int8{1, 2, 3, 4, 5} {
		reason := int8(0)
		if st == 5 {
			reason = closedReasonTimeout
		}
		if err := s.db.Exec("UPDATE mall_orders SET status = ?, closed_reason = ? WHERE order_no = ?", st, reason, o.OrderNo).Error; err != nil {
			t.Fatal(err)
		}
		exists, status, closed, kind, err := s.SeckillOrderState(ctx, o.OrderNo)
		if err != nil || !exists || status != statusName(st) || closed != closedReasonName(reason) || kind != 3 {
			t.Fatalf("state=%v %s %s %d %v", exists, status, closed, kind, err)
		}
	}
	if exists, _, _, _, err := s.SeckillOrderState(ctx, ownedSeckillVoucher(t, s)); err != nil || exists {
		t.Fatalf("missing=%v %v", exists, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, _, _, err := s.SeckillOrderState(canceled, o.OrderNo); err == nil {
		t.Fatal("SQL failure hidden as missing")
	}
}

func TestMarkPaidAfterExpiryDoesNotReviveOrder(t *testing.T) {
	s, g := seckillFixture(t)
	ctx := context.Background()
	o := createSeckillFixtureOrder(t, s, g)
	ageSeckillOrder(t, s, o.OrderNo, 16*time.Minute)
	if expired, _, _, err := s.ExpireSeckillOrder(ctx, o.OrderNo); err != nil || !expired {
		t.Fatalf("expire=%v %v", expired, err)
	}
	cb := Callback{OrderNo: o.OrderNo, Provider: "mock", TradeNo: "task5-late", Paid: true, AmountCent: 123}
	for n := 0; n < 2; n++ {
		if err := s.MarkPaidTx(ctx, cb); err != nil {
			t.Fatal(err)
		}
	}
	assertSeckillPaymentOutcome(t, s, o.OrderNo, false)
	if stockOf(t, s, g) != 17 {
		t.Fatal("late callback touched stock")
	}
}

func assertSeckillPaymentOutcome(t *testing.T, s *Store, no string, paid bool) {
	t.Helper()
	var row orderRow
	var rec paymentRecordRow
	var tasks int64
	if err := s.db.Where("order_no = ?", no).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Where("order_no = ?", no).First(&rec).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&fulfillmentTaskRow{}).Where("order_no = ?", no).Count(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if paid {
		if row.Status != orderStatusPaid || rec.Status != paymentStatusPaid || tasks != 1 {
			t.Fatalf("paid outcome=%+v %+v tasks=%d", row, rec, tasks)
		}
	} else {
		if row.Status != orderStatusClosed || row.ClosedReason != closedReasonTimeout || rec.Status != paymentStatusRefunded || tasks != 0 {
			t.Fatalf("expired outcome=%+v %+v tasks=%d", row, rec, tasks)
		}
	}
}

func TestSeckillCallbackVsExpiryRowLock(t *testing.T) {
	for _, paidWins := range []bool{true, false} {
		t.Run(fmt.Sprintf("paidWins=%v", paidWins), func(t *testing.T) {
			s, g := seckillFixture(t)
			o := createSeckillFixtureOrder(t, s, g)
			ageSeckillOrder(t, s, o.OrderNo, 16*time.Minute)
			winner := openOrderTestStore(t)
			loser := openOrderTestStore(t)
			locked := make(chan struct{})
			release := make(chan struct{})
			attempted := make(chan struct{})
			var once sync.Once
			winner.db.Callback().Query().After("gorm:query").Register("task5-lock-gate", func(tx *gorm.DB) {
				if tx.Statement.Table == "mall_orders" && strings.Contains(tx.Statement.SQL.String(), "FOR UPDATE") {
					once.Do(func() { close(locked); <-release })
				}
			})
			var attemptOnce sync.Once
			loser.db.Callback().Query().Before("gorm:query").Register("task5-lock-attempt", func(tx *gorm.DB) {
				if tx.Statement.Table == "mall_orders" {
					attemptOnce.Do(func() { close(attempted) })
				}
			})
			callback := func(st *Store) error {
				return st.MarkPaidTx(context.Background(), Callback{OrderNo: o.OrderNo, Provider: "mock", TradeNo: "task5-race", Paid: true, AmountCent: 123})
			}
			expire := func(st *Store) error {
				expired, _, _, err := st.ExpireSeckillOrder(context.Background(), o.OrderNo)
				if err == nil && expired == paidWins {
					return fmt.Errorf("expired=%v paidWins=%v", expired, paidWins)
				}
				return err
			}
			first, second := callback, expire
			if !paidWins {
				first, second = expire, callback
			}
			done := make(chan error, 2)
			go func() { done <- first(winner) }()
			select {
			case <-locked:
			case err := <-done:
				t.Fatalf("winner failed before lock: %v", err)
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("lock timeout")
			}
			go func() { done <- second(loser) }()
			select {
			case <-attempted:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("loser query timeout")
			}
			close(release)
			for n := 0; n < 2; n++ {
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("operation timeout")
				}
			}
			assertSeckillPaymentOutcome(t, s, o.OrderNo, paidWins)
			if stockOf(t, s, g) != 17 {
				t.Fatal("race touched stock")
			}
		})
	}
}
