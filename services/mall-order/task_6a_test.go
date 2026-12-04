package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// Task 6a fixtures: one owned managed promotion (policy2) plus its frozen
// promotion.prepare intent. Every row is created in the test-owned schema and
// removed by cleanup; no live market/activity row is touched.

const (
	quoteTestOrdinary int64 = 100
	quoteTestSeckill  int64 = 80
	quoteTestPromoted int64 = 130 // current mutable goods.price_cent, must never be used
	quoteTestOrig     int64 = 999 // current mutable goods.orig_price_cent, must never be used
	quoteTestFace     int64 = 5000
	quoteTestBonus    int64 = 300
)

var quoteTestBase = time.UnixMilli(1796000000000)

type managedFixture struct {
	s                                 *Store
	goodsID, activityID, allocationID uint64
	ordinary, seckill, face, bonus    int64
	itemType                          int8
	start, end                        time.Time
	prepare                           []byte
	vouchers                          []string
}

func (f *managedFixture) deadline() int64 { return f.end.UnixMilli() }

func newManagedFixture(t *testing.T, s *Store, itemType int8, face, bonus int64) *managedFixture {
	t.Helper()
	f := &managedFixture{s: s, ordinary: quoteTestOrdinary, seckill: quoteTestSeckill, face: face, bonus: bonus, itemType: itemType, start: quoteTestBase.Add(-time.Hour), end: quoteTestBase.Add(time.Hour)}
	g := goodsRow{Type: itemType, CategoryID: 1, Name: "task6a-owned", PriceCent: quoteTestPromoted, OrigPriceCent: quoteTestOrig, FaceValueCent: face, BonusCent: bonus, Stock: 17, Limited: 1, OnSale: 1}
	if err := s.db.Create(&g).Error; err != nil {
		t.Fatal(err)
	}
	f.goodsID = g.ID
	if err := s.db.Exec("INSERT INTO seckill_activities (goods_id,seckill_price_cent,total_stock,start_at,end_at,status,policy_version,promotion_version,ordinary_price_cent,effective_deadline_ms,promotion_state,allocation_source) VALUES (?,?,10,?,?,2,2,1,?,?,2,'finite_goods')",
		f.goodsID, f.seckill, f.start, f.end, f.ordinary, f.end.UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Raw("SELECT id FROM seckill_activities WHERE goods_id=?", f.goodsID).Scan(&f.activityID).Error; err != nil || f.activityID == 0 {
		t.Fatal("activity id", err)
	}
	if err := s.db.Exec("INSERT INTO mall_inventory_allocations (activity_id,goods_id,source,total,created_at_ms,updated_at_ms) VALUES (?,?,'finite_goods',10,?,?)",
		f.activityID, f.goodsID, quoteTestBase.UnixMilli(), quoteTestBase.UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Raw("SELECT id FROM mall_inventory_allocations WHERE activity_id=?", f.activityID).Scan(&f.allocationID).Error; err != nil || f.allocationID == 0 {
		t.Fatal("allocation id", err)
	}
	if err := s.db.Exec("UPDATE seckill_activities SET allocation_id=? WHERE id=?", f.allocationID, f.activityID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("UPDATE goods SET sale_mode=2,sale_mode_version=1,active_promotion_id=? WHERE id=?", f.activityID, f.goodsID).Error; err != nil {
		t.Fatal(err)
	}
	f.prepare = f.preparePayload(1, face, bonus)
	if err := f.writePrepare(t, f.prepare, 1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.cleanup(t) })
	return f
}

func (f *managedFixture) preparePayload(version uint64, face, bonus int64) []byte {
	raw, err := json.Marshal(map[string]any{
		"schema_version": 1, "activity_id": f.activityID, "goods_id": f.goodsID, "allocation_id": f.allocationID,
		"allocation_source": "finite_goods", "quantity": 10, "ordinary_price_cent": f.ordinary, "seckill_price_cent": f.seckill,
		"start_at_ms": f.start.UnixMilli(), "end_at_ms": f.end.UnixMilli(), "effective_deadline_ms": f.end.UnixMilli(),
		"promotion_version": version, "item_type": f.itemType, "face_cent": face, "bonus_cent": bonus, "operator": "merchant",
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func (f *managedFixture) writePrepare(t *testing.T, raw []byte, version uint64) error {
	t.Helper()
	now := quoteTestBase.UnixMilli()
	return f.s.db.Exec(`INSERT INTO mall_message_outbox (event_id,topic,event_type,schema_version,aggregate_id,aggregate_version,occurred_at_ms,payload_raw,payload,deliver_at,next_run_at,status,created_at,updated_at)
		VALUES (?,?,?,1,?,1,?,?,?,0,1,1,?,?)`, fmt.Sprintf("promotion.prepare:%d:%d", f.activityID, version), "mall_seckill_orders_v2", "promotion.prepare",
		fmt.Sprint(f.activityID), now, raw, string(raw), now, now).Error
}

func (f *managedFixture) snapshot(voucher, eventID string, accepted time.Time) ManagedSeckillSnapshot {
	f.vouchers = append(f.vouchers, voucher)
	return ManagedSeckillSnapshot{
		EventID: eventID, Voucher: voucher,
		TenantID: 920601, ActivityID: f.activityID, AllocationID: f.allocationID, GoodsID: f.goodsID, PromotionVersion: 1,
		PolicyVersion: 2, AcceptedAtMS: accepted.UnixMilli(), StartAtMS: f.start.UnixMilli(), EndAtMS: f.end.UnixMilli(),
		OrdinaryPriceCent: f.ordinary, SeckillPriceCent: f.seckill, FaceValueCent: f.face, BonusCent: f.bonus, ItemType: f.itemType,
	}
}

func (f *managedFixture) cleanup(t *testing.T) {
	t.Helper()
	for _, v := range f.vouchers {
		for _, q := range []string{
			"DELETE FROM mall_order_quotes WHERE order_no=?", "DELETE FROM mall_order_origins WHERE order_no=?",
			"DELETE FROM mall_deadline_tasks WHERE order_no=?", "DELETE FROM payment_records WHERE order_no=?",
			"DELETE FROM fulfillment_tasks WHERE order_no=?", "DELETE FROM mall_order_items WHERE order_no=?",
			"DELETE FROM mall_orders WHERE order_no=?", "DELETE FROM mall_message_outbox WHERE aggregate_id=?",
		} {
			if err := f.s.db.Exec(q, v).Error; err != nil {
				t.Error(err)
			}
		}
	}
	for _, q := range []string{
		"DELETE FROM mall_message_outbox WHERE event_id=?",
		"DELETE FROM mall_inventory_allocations WHERE activity_id=?", "DELETE FROM seckill_activities WHERE id=?",
		"DELETE FROM goods WHERE id=?",
	} {
		arg := any(f.activityID)
		if strings.Contains(q, "event_id") {
			arg = fmt.Sprintf("promotion.prepare:%d:1", f.activityID)
		}
		if strings.Contains(q, "goods") {
			arg = f.goodsID
		}
		if err := f.s.db.Exec(q, arg).Error; err != nil {
			t.Error(err)
		}
	}
}

func managedTestStore(t *testing.T) *Store {
	t.Helper()
	s := openOrderTestStore(t)
	s.managedQuotes = true
	s.rocketMQTasks = true
	return s
}

func quoteOf(t *testing.T, s *Store, orderNo string, version uint64) Quote {
	t.Helper()
	var row quoteRow
	if err := s.db.Where("order_no=? AND quote_version=?", orderNo, version).Take(&row).Error; err != nil {
		t.Fatalf("quote %s v%d: %v", orderNo, version, err)
	}
	return Quote{Version: row.QuoteVersion, Phase: row.PricePhase, AmountCent: row.AmountCent, DiscountDeadline: time.UnixMilli(row.DiscountDeadlineMS), PaymentDeadline: time.UnixMilli(row.PaymentDeadlineMS)}
}

func originOf(t *testing.T, s *Store, orderNo string) quoteOriginRow {
	t.Helper()
	var row quoteOriginRow
	if err := s.db.Where("order_no=?", orderNo).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func managedOrderOf(t *testing.T, s *Store, orderNo string) managedOrderRow {
	t.Helper()
	var row managedOrderRow
	if err := s.db.Where("order_no=?", orderNo).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func deadlineRowsOf(t *testing.T, s *Store, orderNo string) []deadlineRow {
	t.Helper()
	var rows []deadlineRow
	if err := s.db.Where("order_no=?", orderNo).Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func deadlineRowFor(t *testing.T, s *Store, orderNo, taskType string, version uint64) deadlineRow {
	t.Helper()
	for _, r := range deadlineRowsOf(t, s, orderNo) {
		if r.TaskType == taskType && r.Version == version {
			return r
		}
	}
	t.Fatalf("missing deadline %s v%d for %s", taskType, version, orderNo)
	return deadlineRow{}
}

func closedEventsOf(t *testing.T, s *Store, orderNo string) []messageOutboxRow {
	t.Helper()
	var rows []messageOutboxRow
	if err := s.db.Where("aggregate_id=? AND event_type='order.closed'", orderNo).Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func quoteRowCount(t *testing.T, s *Store, orderNo string) int64 {
	t.Helper()
	var n int64
	if err := s.db.Table("mall_order_quotes").Where("order_no=?", orderNo).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// ---------------------------------------------------------------------------
// CreateManagedSeckillOrder

func TestCreateManagedRequiresExplicitFlagsBeforeSQL(t *testing.T) {
	for _, tc := range []struct {
		name        string
		managed, mq bool
	}{
		{"both-off", false, false}, {"managed-only", true, false}, {"mq-only", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("flag rejection reached SQL: %v", r)
				}
			}()
			s := &Store{managedQuotes: tc.managed, rocketMQTasks: tc.mq}
			ord, err := s.CreateManagedSeckillOrder(context.Background(), ManagedSeckillSnapshot{})
			if err == nil || ord != nil {
				t.Fatal("disabled managed quotes accepted")
			}
		})
	}
}

func TestCreateManagedInitialPhaseAndDeadlines(t *testing.T) {
	cases := []struct {
		name      string
		offset    time.Duration
		phase     string
		amount    int64
		status    string
		closed    bool
		quoteTask bool
	}{
		{"D-1ms", -time.Millisecond, "promotion", quoteTestSeckill, "created", false, true},
		{"D", 0, "ordinary", quoteTestOrdinary, "created", false, false},
		{"D+30min-1ms", 30*time.Minute - time.Millisecond, "ordinary", quoteTestOrdinary, "created", false, false},
		{"D+30min", 30 * time.Minute, "ordinary", quoteTestOrdinary, "closed", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := managedTestStore(t)
			f := newManagedFixture(t, s, typeGeneral, 0, 0)
			s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(tc.offset) }
			accepted := f.start.Add(time.Minute)
			voucher := genOrderNo()
			snap := f.snapshot(voucher, "seckill.reservation:"+voucher, accepted)
			ord, err := s.CreateManagedSeckillOrder(context.Background(), snap)
			if err != nil {
				t.Fatal(err)
			}
			if ord.OrderNo != voucher || ord.Kind != orderKindSeckill || ord.TenantID != snap.TenantID || ord.Status != tc.status || ord.AmountCent != tc.amount || ord.IdemKey != "seckill:"+voucher {
				t.Fatalf("order=%+v", ord)
			}
			if ord.Quote == nil || ord.Quote.Version != 1 || ord.Quote.Phase != tc.phase || ord.Quote.AmountCent != tc.amount {
				t.Fatalf("quote=%+v", ord.Quote)
			}
			wantPayment := time.UnixMilli(f.deadline() + (30 * time.Minute).Milliseconds())
			if !ord.Quote.DiscountDeadline.Equal(time.UnixMilli(f.deadline())) || !ord.Quote.PaymentDeadline.Equal(wantPayment) {
				t.Fatalf("quote deadlines=%+v", ord.Quote)
			}
			row := managedOrderOf(t, s, voucher)
			if row.CurrentQuoteVersion != 1 || row.Status != map[string]int8{"created": orderStatusCreated, "closed": orderStatusClosed}[tc.status] {
				t.Fatalf("row=%+v", row)
			}
			origin := originOf(t, s, voucher)
			if origin.EventID != snap.EventID || origin.ActivityID != f.activityID || origin.AllocationID != f.allocationID || origin.GoodsID != f.goodsID || origin.OrdinaryPriceCent != f.ordinary || origin.SeckillPriceCent != f.seckill || origin.AcceptedAtMS != snap.AcceptedAtMS {
				t.Fatalf("origin=%+v", origin)
			}
			if got := quoteOf(t, s, voucher, 1); got.AmountCent != tc.amount || got.Phase != tc.phase {
				t.Fatalf("history=%+v", got)
			}
			var item orderItemRow
			if err := s.db.Where("order_no=?", voucher).Take(&item).Error; err != nil {
				t.Fatal(err)
			}
			if item.Type != f.itemType || item.GoodsID != f.goodsID || item.Qty != 1 || item.PriceSnapshotCent != tc.amount || item.FaceValueCent != f.face || item.BonusCent != f.bonus {
				t.Fatalf("item=%+v", item)
			}
			tasks := deadlineRowsOf(t, s, voucher)
			wantTasks := 1
			if tc.quoteTask {
				wantTasks = 2
			}
			if tc.closed {
				// An already-final-deadline order has no payable window: no deadlines.
				wantTasks = 0
			}
			if len(tasks) != wantTasks {
				t.Fatalf("deadline tasks=%+v want=%d", tasks, wantTasks)
			}
			if tc.quoteTask {
				qd := deadlineRowFor(t, s, voucher, "promotion_quote_deadline", 1)
				if qd.DueAt != f.deadline() {
					t.Fatalf("quote deadline=%+v", qd)
				}
			}
			if !tc.closed {
				pt := deadlineRowFor(t, s, voucher, "promotion_payment_timeout", 1)
				if pt.DueAt != wantPayment.UnixMilli() {
					t.Fatalf("payment deadline=%+v", pt)
				}
			}
			events := closedEventsOf(t, s, voucher)
			if tc.closed {
				if len(events) != 1 || events[0].EventID != fmt.Sprintf("order.closed:%s:1", voucher) || events[0].Topic != "mall_order_events_v1" || events[0].DeliverAt != 0 {
					t.Fatalf("close events=%+v", events)
				}
			} else if len(events) != 0 {
				t.Fatalf("unexpected close events=%+v", events)
			}
			if stockOf(t, s, f.goodsID) != 17 {
				t.Fatal("create touched goods.stock")
			}
		})
	}
}

func TestCreateManagedRestoresOrdinaryPriceNotMutableGoods(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	// Mutable goods price/划线价 differ from the frozen ordinary price; neither may
	// become the recovery price.
	s.now = func() time.Time { return time.UnixMilli(f.deadline()) }
	voucher := genOrderNo()
	ord, err := s.CreateManagedSeckillOrder(context.Background(), f.snapshot(voucher, "seckill.reservation:"+voucher, f.start.Add(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	if ord.AmountCent != f.ordinary || ord.Quote.AmountCent != f.ordinary {
		t.Fatalf("ordinary recovery used mutable goods: %+v", ord)
	}
}

func TestCreateManagedReplayAndConflicts(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(-time.Minute) }
	accepted := f.start.Add(time.Minute)
	voucher := genOrderNo()
	eventID := "seckill.reservation:" + voucher
	snap := f.snapshot(voucher, eventID, accepted)
	first, err := s.CreateManagedSeckillOrder(context.Background(), snap)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.CreateManagedSeckillOrder(context.Background(), snap)
	if err != nil || replay.ID != first.ID || replay.OrderNo != voucher || replay.Quote == nil || replay.Quote.Version != 1 {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	for _, tc := range []struct {
		table string
		want  int64
	}{{"mall_orders", 1}, {"mall_order_items", 1}, {"mall_order_origins", 1}, {"mall_order_quotes", 1}, {"mall_deadline_tasks", 2}} {
		var n int64
		if err := s.db.Table(tc.table).Where("order_no=?", voucher).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != tc.want {
			t.Fatalf("%s rows=%d want=%d", tc.table, n, tc.want)
		}
	}
	// Mutable goods edits must not break replay.
	if err := s.db.Exec("UPDATE goods SET price_cent=?,orig_price_cent=?,face_value_cent=1,bonus_cent=2 WHERE id=?", quoteTestPromoted+1, quoteTestOrig+1, f.goodsID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateManagedSeckillOrder(context.Background(), snap); err != nil {
		t.Fatalf("mutable goods drift broke replay: %v", err)
	}
	conflicts := map[string]func(ManagedSeckillSnapshot) ManagedSeckillSnapshot{
		"event":      func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot { m.EventID += "x"; return m },
		"tenant":     func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot { m.TenantID++; return m },
		"activity":   func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot { m.ActivityID++; return m },
		"allocation": func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot { m.AllocationID++; return m },
		"goods":      func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot { m.GoodsID++; return m },
		"ordinary":   func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot { m.OrdinaryPriceCent++; return m },
		"seckill":    func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot { m.SeckillPriceCent++; return m },
		"face":       func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot { m.FaceValueCent++; return m },
		"bonus":      func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot { m.BonusCent++; return m },
		"itemtype": func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot {
			// Keep the alternative snapshot itself valid so only the origin differs.
			m.ItemType, m.FaceValueCent, m.BonusCent = 2, 1, 1
			return m
		},
		"accepted": func(m ManagedSeckillSnapshot) ManagedSeckillSnapshot { m.AcceptedAtMS++; return m },
	}
	for name, mutate := range conflicts {
		t.Run(name, func(t *testing.T) {
			_, err := s.CreateManagedSeckillOrder(context.Background(), mutate(snap))
			assertMallCode(t, err, mallerr.CodeIdempotencyConflict)
		})
	}
	// Same event id bound to a different voucher conflicts without new rows.
	otherVoucher := genOrderNo()
	f.vouchers = append(f.vouchers, otherVoucher)
	_, err = s.CreateManagedSeckillOrder(context.Background(), f.snapshot(otherVoucher, eventID, accepted))
	assertMallCode(t, err, mallerr.CodeIdempotencyConflict)
	if got := quoteRowCount(t, s, voucher); got != 1 {
		t.Fatalf("replay/conflicts added quote history: %d", got)
	}
	var origins int64
	if err := s.db.Table("mall_order_origins").Where("activity_id=?", f.activityID).Count(&origins).Error; err != nil || origins != 1 {
		t.Fatalf("origins=%d %v", origins, err)
	}
}

func TestCreateManagedRejectsCorruptBeforeWrites(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(-time.Minute) }
	accepted := f.start.Add(time.Minute)
	voucher := genOrderNo()
	base := f.snapshot(voucher, "seckill.reservation:"+voucher, accepted)
	bad := map[string]func(*ManagedSeckillSnapshot){
		"empty-event":     func(m *ManagedSeckillSnapshot) { m.EventID = "" },
		"long-event":      func(m *ManagedSeckillSnapshot) { m.EventID = strings.Repeat("a", 129) },
		"space-event":     func(m *ManagedSeckillSnapshot) { m.EventID = "bad event" },
		"voucher-shape":   func(m *ManagedSeckillSnapshot) { m.Voucher = "S20261128123456000000" },
		"policy1":         func(m *ManagedSeckillSnapshot) { m.PolicyVersion = 1 },
		"zero-tenant":     func(m *ManagedSeckillSnapshot) { m.TenantID = 0 },
		"unsafe-goods":    func(m *ManagedSeckillSnapshot) { m.GoodsID = 1 << 53 },
		"zero-activity":   func(m *ManagedSeckillSnapshot) { m.ActivityID = 0 },
		"zero-allocation": func(m *ManagedSeckillSnapshot) { m.AllocationID = 0 },
		"zero-version":    func(m *ManagedSeckillSnapshot) { m.PromotionVersion = 0 },
		"bad-start":       func(m *ManagedSeckillSnapshot) { m.StartAtMS = 0 },
		"bad-end":         func(m *ManagedSeckillSnapshot) { m.EndAtMS = m.StartAtMS },
		"bad-accepted":    func(m *ManagedSeckillSnapshot) { m.AcceptedAtMS = m.StartAtMS - 1 },
		"late-accepted":   func(m *ManagedSeckillSnapshot) { m.AcceptedAtMS = m.EndAtMS },
		"bad-ordinary":    func(m *ManagedSeckillSnapshot) { m.OrdinaryPriceCent = 0 },
		"bad-seckill":     func(m *ManagedSeckillSnapshot) { m.SeckillPriceCent = 0 },
		"seckill-above":   func(m *ManagedSeckillSnapshot) { m.SeckillPriceCent = m.OrdinaryPriceCent + 1 },
		"bad-face":        func(m *ManagedSeckillSnapshot) { m.FaceValueCent = -1 },
		"bad-itemtype":    func(m *ManagedSeckillSnapshot) { m.ItemType = 3 },
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			snap := base
			mutate(&snap)
			ord, err := s.CreateManagedSeckillOrder(context.Background(), snap)
			if err == nil || ord != nil {
				t.Fatalf("invalid snapshot accepted: %+v", ord)
			}
		})
	}
	for _, table := range []string{"mall_orders", "mall_order_items", "mall_order_origins", "mall_order_quotes", "mall_deadline_tasks"} {
		var n int64
		if err := s.db.Table(table).Where("order_no=?", voucher).Count(&n).Error; err != nil || n != 0 {
			t.Fatalf("invalid snapshot wrote %s=%d %v", table, n, err)
		}
	}
}

func TestCreateManagedValidatesFrozenPrepareNotMutableGoods(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeCredit, quoteTestFace, quoteTestBonus)
	s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(-time.Minute) }
	accepted := f.start.Add(time.Minute)
	// Mutating goods fulfillment fields must not change the frozen authority.
	if err := s.db.Exec("UPDATE goods SET face_value_cent=1,bonus_cent=2,type=1 WHERE id=?", f.goodsID).Error; err != nil {
		t.Fatal(err)
	}
	voucher := genOrderNo()
	ord, err := s.CreateManagedSeckillOrder(context.Background(), f.snapshot(voucher, "seckill.reservation:"+voucher, accepted))
	if err != nil {
		t.Fatalf("frozen prepare rejected: %v", err)
	}
	if ord.Items[0].FaceValueCent != quoteTestFace || ord.Items[0].BonusCent != quoteTestBonus || ord.Items[0].Type != typeCredit {
		t.Fatalf("fulfillment not frozen: %+v", ord.Items[0])
	}
	// A snapshot whose fulfillment differs from the durable prepare is refused.
	bad := f.snapshot(genOrderNo(), "seckill.reservation:x", accepted)
	bad.FaceValueCent++
	if _, err := s.CreateManagedSeckillOrder(context.Background(), bad); err == nil {
		t.Fatal("mismatched frozen fulfillment accepted")
	}
}

func TestCreateManagedRejectsMissingOrCorruptPrepare(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(-time.Minute) }
	accepted := f.start.Add(time.Minute)
	cases := map[string]func(){
		"missing": func() {
			if err := s.db.Exec("DELETE FROM mall_message_outbox WHERE event_id=?", fmt.Sprintf("promotion.prepare:%d:1", f.activityID)).Error; err != nil {
				t.Fatal(err)
			}
		},
		"bad-identity": func() {
			if err := s.db.Exec("UPDATE mall_message_outbox SET topic='foreign' WHERE event_id=?", fmt.Sprintf("promotion.prepare:%d:1", f.activityID)).Error; err != nil {
				t.Fatal(err)
			}
		},
		"bad-payload": func() {
			if err := s.db.Exec("UPDATE mall_message_outbox SET payload_raw='{\"schema_version\":1}',payload='{\"schema_version\":1}' WHERE event_id=?", fmt.Sprintf("promotion.prepare:%d:1", f.activityID)).Error; err != nil {
				t.Fatal(err)
			}
		},
		"extra-field": func() {
			raw := append(append([]byte(nil), f.prepare[:len(f.prepare)-1]...), []byte(`,"extra":1}`)...)
			if err := s.db.Exec("UPDATE mall_message_outbox SET payload_raw=?,payload=? WHERE event_id=?", raw, string(raw), fmt.Sprintf("promotion.prepare:%d:1", f.activityID)).Error; err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			// Re-seed a clean fixture per case by restoring after damage.
			event := fmt.Sprintf("promotion.prepare:%d:1", f.activityID)
			var stored struct{ PayloadRaw []byte }
			if err := s.db.Raw("SELECT payload_raw FROM mall_message_outbox WHERE event_id=?", event).Scan(&stored).Error; err != nil {
				t.Fatal(err)
			}
			raw := stored.PayloadRaw
			damage()
			defer func() {
				if err := s.db.Exec("DELETE FROM mall_message_outbox WHERE event_id=?", event).Error; err != nil {
					t.Error(err)
				}
				if raw != nil {
					now := quoteTestBase.UnixMilli()
					if err := s.db.Exec(`INSERT INTO mall_message_outbox (event_id,topic,event_type,schema_version,aggregate_id,aggregate_version,occurred_at_ms,payload_raw,payload,deliver_at,next_run_at,status,created_at,updated_at)
						VALUES (?,?,?,1,?,1,?,?,?,0,1,1,?,?)`, event, "mall_seckill_orders_v2", "promotion.prepare", fmt.Sprint(f.activityID), now, raw, string(raw), now, now).Error; err != nil {
						t.Error(err)
					}
				}
			}()
			if _, err := s.CreateManagedSeckillOrder(context.Background(), f.snapshot(genOrderNo(), "seckill.reservation:z", accepted)); err == nil {
				t.Fatal("corrupt prepare accepted")
			}
		})
	}
}

func TestCreateManagedRejectsRetryableActivityStates(t *testing.T) {
	for _, state := range []int8{mallsale.StatePreparing, mallsale.StateRecoveryBlocked} {
		t.Run(fmt.Sprint(state), func(t *testing.T) {
			s := managedTestStore(t)
			f := newManagedFixture(t, s, typeGeneral, 0, 0)
			s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(-time.Minute) }
			if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=?,status=1 WHERE id=?", state, f.activityID).Error; err != nil {
				t.Fatal(err)
			}
			_, err := s.CreateManagedSeckillOrder(context.Background(), f.snapshot(genOrderNo(), "seckill.reservation:r", f.start.Add(time.Minute)))
			if !errors.Is(err, ErrTaskNotReady) {
				t.Fatalf("state %d error=%v want ErrTaskNotReady", state, err)
			}
			var n int64
			if err := s.db.Table("mall_orders").Count(&n).Error; err != nil || n != 0 {
				t.Fatalf("retryable state wrote orders=%d %v", n, err)
			}
		})
	}
}

func TestCreateManagedLateMessageAcceptedBeforeEarlierStop(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	stop := f.end.Add(-10 * time.Minute)
	if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=3,status=3,stop_at_ms=?,effective_deadline_ms=?,promotion_version=2 WHERE id=?", stop.UnixMilli(), stop.UnixMilli(), f.activityID).Error; err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return stop.Add(time.Minute) }
	// Accepted before the stop instant, processed late: ordinary at frozen price.
	ord, err := s.CreateManagedSeckillOrder(context.Background(), f.snapshot(genOrderNo(), "seckill.reservation:s", stop.Add(-time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	if ord.AmountCent != f.ordinary || ord.Quote.Phase != "ordinary" || ord.Quote.PaymentDeadline.UnixMilli() != stop.Add(30*time.Minute).UnixMilli() {
		t.Fatalf("late message=%+v", ord)
	}
	// Accepted at/after the stop is refused.
	if _, err := s.CreateManagedSeckillOrder(context.Background(), f.snapshot(genOrderNo(), "seckill.reservation:t", stop)); err == nil {
		t.Fatal("acceptance after stop allowed")
	}
}

func TestCreateManagedAtomicRollback(t *testing.T) {
	for _, table := range []string{"mall_order_quotes", "mall_order_origins", "mall_order_items"} {
		t.Run(table, func(t *testing.T) {
			s := managedTestStore(t)
			f := newManagedFixture(t, s, typeGeneral, 0, 0)
			s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(-time.Minute) }
			injected := errors.New("task6a injected failure")
			if err := s.db.Callback().Create().Before("gorm:create").Register("task6a-fail", func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					tx.AddError(injected)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.db.Callback().Create().Remove("task6a-fail") })
			voucher := genOrderNo()
			f.vouchers = append(f.vouchers, voucher)
			if _, err := s.CreateManagedSeckillOrder(context.Background(), f.snapshot(voucher, "seckill.reservation:"+voucher, f.start.Add(time.Minute))); !errors.Is(err, injected) {
				t.Fatalf("injected failure not returned: %v", err)
			}
			for _, check := range []string{"mall_orders", "mall_order_items", "mall_order_origins", "mall_order_quotes", "mall_deadline_tasks"} {
				var n int64
				if err := s.db.Table(check).Where("order_no=?", voucher).Count(&n).Error; err != nil || n != 0 {
					t.Fatalf("%s not rolled back: %d %v", check, n, err)
				}
			}
			var outbox int64
			if err := s.db.Table("mall_message_outbox").Where("aggregate_id=?", voucher).Count(&outbox).Error; err != nil || outbox != 0 {
				t.Fatalf("outbox not rolled back: %d %v", outbox, err)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// RefreshQuoteTx

func createPromotionOrder(t *testing.T, s *Store, f *managedFixture) (*Order, ManagedSeckillSnapshot) {
	t.Helper()
	s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(-time.Minute) }
	voucher := genOrderNo()
	snap := f.snapshot(voucher, "seckill.reservation:"+voucher, f.start.Add(time.Minute))
	ord, err := s.CreateManagedSeckillOrder(context.Background(), snap)
	if err != nil {
		t.Fatal(err)
	}
	return ord, snap
}

func refresh(t *testing.T, s *Store, orderNo string, now time.Time) (Quote, QuoteTransition) {
	t.Helper()
	var q Quote
	var tr QuoteTransition
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var err error
		q, tr, err = s.RefreshQuoteTx(context.Background(), tx, orderNo, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return q, tr
}

func TestRefreshQuoteCrossDeadlineRepriceOnce(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	D := time.UnixMilli(f.deadline())
	// In-flight/failed payment rows of the old version are invalidated; terminal
	// rows stay untouched.
	for i, status := range []int8{paymentStatusCreated, paymentStatusFailed, paymentStatusPaid, paymentStatusRefunded} {
		if err := s.db.Exec("INSERT INTO payment_records (order_no,provider,provider_trade_no,status,amount_cent,created_at,updated_at) VALUES (?,?,?,?,?,NOW(3),NOW(3))",
			ord.OrderNo, "mock", fmt.Sprintf("task6a-%d", i), status, 80).Error; err != nil {
			t.Fatal(err)
		}
	}
	originBefore := originOf(t, s, ord.OrderNo)
	q, tr := refresh(t, s, ord.OrderNo, D)
	if !tr.Repriced || tr.Closed || q.Version != 2 || q.Phase != "ordinary" || q.AmountCent != f.ordinary || !q.PaymentDeadline.Equal(D.Add(30*time.Minute)) {
		t.Fatalf("reprice=%+v %+v", q, tr)
	}
	if originOf(t, s, ord.OrderNo) != originBefore {
		t.Fatal("reprice mutated immutable origin")
	}
	if got := quoteOf(t, s, ord.OrderNo, 1); got.Phase != "promotion" || got.AmountCent != f.seckill {
		t.Fatalf("history v1 changed: %+v", got)
	}
	row := managedOrderOf(t, s, ord.OrderNo)
	if row.CurrentQuoteVersion != 2 || row.AmountCent != f.ordinary {
		t.Fatalf("order row=%+v", row)
	}
	var item orderItemRow
	if err := s.db.Where("order_no=?", ord.OrderNo).Take(&item).Error; err != nil || item.PriceSnapshotCent != f.ordinary {
		t.Fatalf("item display price=%+v %v", item, err)
	}
	for i, want := range []int8{paymentStatusInvalidated, paymentStatusInvalidated, paymentStatusPaid, paymentStatusRefunded} {
		var got int8
		if err := s.db.Raw("SELECT status FROM payment_records WHERE order_no=? AND provider_trade_no=?", ord.OrderNo, fmt.Sprintf("task6a-%d", i)).Scan(&got).Error; err != nil || got != want {
			t.Fatalf("payment %d status=%d want %d %v", i, got, want, err)
		}
	}
	deadlineRowFor(t, s, ord.OrderNo, "promotion_payment_timeout", 2)
	if got := deadlineRowsOf(t, s, ord.OrderNo); len(got) != 3 {
		t.Fatalf("deadline rows=%+v want v1 quote+payment and v2 payment", got)
	}
	// Repeated wake at the same instant never adds a version or moves a deadline.
	before := managedOrderOf(t, s, ord.OrderNo)
	q2, tr2 := refresh(t, s, ord.OrderNo, D)
	if tr2.Repriced || tr2.Closed || q2.Version != 2 || managedOrderOf(t, s, ord.OrderNo) != before || quoteRowCount(t, s, ord.OrderNo) != 2 {
		t.Fatalf("repeat refresh changed state: %+v %+v", q2, tr2)
	}
	// Before the final deadline: still ordinary, no new version.
	if q3, tr3 := refresh(t, s, ord.OrderNo, D.Add(30*time.Minute-time.Millisecond)); tr3.Repriced || tr3.Closed || q3.Version != 2 {
		t.Fatalf("pre-final refresh=%+v %+v", q3, tr3)
	}
	// Final deadline: close exactly once.
	q4, tr4 := refresh(t, s, ord.OrderNo, D.Add(30*time.Minute))
	if !tr4.Closed || tr4.Repriced || q4.Version != 2 {
		t.Fatalf("close=%+v %+v", q4, tr4)
	}
	closed := managedOrderOf(t, s, ord.OrderNo)
	if closed.Status != orderStatusClosed || closed.ClosedReason != closedReasonTimeout {
		t.Fatalf("closed row=%+v", closed)
	}
	events := closedEventsOf(t, s, ord.OrderNo)
	if len(events) != 1 || events[0].EventID != fmt.Sprintf("order.closed:%s:2", ord.OrderNo) || events[0].Topic != "mall_order_events_v1" {
		t.Fatalf("close events=%+v", events)
	}
	if _, tr5 := refresh(t, s, ord.OrderNo, D.Add(31*time.Minute)); tr5.Closed || tr5.Repriced || len(closedEventsOf(t, s, ord.OrderNo)) != 1 || quoteRowCount(t, s, ord.OrderNo) != 2 {
		t.Fatalf("repeat close mutated state: %+v", tr5)
	}
}

func TestRefreshQuoteEarlierStopDeadlineOnlyAndReprice(t *testing.T) {
	t.Run("deadline-only-before-D", func(t *testing.T) {
		s := managedTestStore(t)
		f := newManagedFixture(t, s, typeGeneral, 0, 0)
		ord, _ := createPromotionOrder(t, s, f)
		early := time.UnixMilli(f.deadline()).Add(-10 * time.Minute)
		if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=3,status=3,stop_at_ms=?,effective_deadline_ms=?,promotion_version=2 WHERE id=?", early.UnixMilli(), early.UnixMilli(), f.activityID).Error; err != nil {
			t.Fatal(err)
		}
		q, tr := refresh(t, s, ord.OrderNo, early.Add(-time.Minute))
		if tr.Repriced || tr.Closed || q.Version != 2 || q.Phase != "promotion" || q.AmountCent != f.seckill || !q.DiscountDeadline.Equal(early) || !q.PaymentDeadline.Equal(early.Add(30*time.Minute)) {
			t.Fatalf("deadline-only=%+v %+v", q, tr)
		}
		if quoteRowCount(t, s, ord.OrderNo) != 2 {
			t.Fatal("deadline-only change did not append one version")
		}
		// Same earlier D again: zero new versions.
		if _, tr2 := refresh(t, s, ord.OrderNo, early.Add(-time.Minute)); tr2.Repriced || tr2.Closed || quoteRowCount(t, s, ord.OrderNo) != 2 {
			t.Fatalf("repeat earlier stop=%+v", tr2)
		}
	})
	t.Run("earlier-stop-crosses-now", func(t *testing.T) {
		s := managedTestStore(t)
		f := newManagedFixture(t, s, typeGeneral, 0, 0)
		ord, _ := createPromotionOrder(t, s, f)
		early := time.UnixMilli(f.deadline()).Add(-10 * time.Minute)
		if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=3,status=3,stop_at_ms=?,effective_deadline_ms=?,promotion_version=2 WHERE id=?", early.UnixMilli(), early.UnixMilli(), f.activityID).Error; err != nil {
			t.Fatal(err)
		}
		q, tr := refresh(t, s, ord.OrderNo, early.Add(time.Minute))
		if !tr.Repriced || tr.Closed || q.Version != 2 || q.Phase != "ordinary" || q.AmountCent != f.ordinary || !q.PaymentDeadline.Equal(early.Add(30*time.Minute)) {
			t.Fatalf("earlier stop reprice=%+v %+v", q, tr)
		}
		if quoteRowCount(t, s, ord.OrderNo) != 2 {
			t.Fatal("earlier stop added more than one version")
		}
	})
	t.Run("late-stop-never-extends", func(t *testing.T) {
		s := managedTestStore(t)
		f := newManagedFixture(t, s, typeGeneral, 0, 0)
		ord, _ := createPromotionOrder(t, s, f)
		late := time.UnixMilli(f.deadline()).Add(time.Hour)
		if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=3,status=3,stop_at_ms=?,promotion_version=2 WHERE id=?", late.UnixMilli(), f.activityID).Error; err != nil {
			t.Fatal(err)
		}
		// effective_deadline_ms intentionally stays at the frozen end.
		q, tr := refresh(t, s, ord.OrderNo, time.UnixMilli(f.deadline()).Add(-time.Minute))
		if tr.Repriced || tr.Closed || q.Version != 1 || !q.DiscountDeadline.Equal(time.UnixMilli(f.deadline())) {
			t.Fatalf("late stop extended/repriced=%+v %+v", q, tr)
		}
	})
}

func TestCreateManagedReplayUsesImmutableOriginOnly(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(-time.Minute) }
	accepted := f.start.Add(time.Minute)
	voucher := genOrderNo()
	snap := f.snapshot(voucher, "seckill.reservation:"+voucher, accepted)
	first, err := s.CreateManagedSeckillOrder(context.Background(), snap)
	if err != nil {
		t.Fatal(err)
	}
	// After a cross-D reprice the replay still returns the same order and the
	// same immutable identity; it must not re-check mutable display amount.
	if _, tr := refresh(t, s, voucher, time.UnixMilli(f.deadline())); !tr.Repriced {
		t.Fatalf("expected reprice: %+v", tr)
	}
	replay, err := s.CreateManagedSeckillOrder(context.Background(), snap)
	if err != nil || replay.ID != first.ID || replay.OrderNo != voucher {
		t.Fatalf("replay after reprice=%+v err=%v", replay, err)
	}
	if replay.Quote == nil || replay.Quote.Version != 2 || replay.Quote.AmountCent != f.ordinary {
		t.Fatalf("replay quote=%+v", replay.Quote)
	}
	// Even if the activity later enters state4, the same acceptance event replays
	// without rewriting the accepted origin.
	if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=4 WHERE id=?", f.activityID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateManagedSeckillOrder(context.Background(), snap); err != nil {
		t.Fatalf("state4 broke replay: %v", err)
	}
	// Paid/closed replay returns the same order without re-quoting or new tasks.
	for _, status := range []int8{orderStatusPaid, orderStatusClosed} {
		if err := s.db.Exec("UPDATE mall_orders SET status=?, closed_reason=? WHERE order_no=?", status, closedReasonTimeout, voucher).Error; err != nil {
			t.Fatal(err)
		}
		quotes, tasks := quoteRowCount(t, s, voucher), int64(len(deadlineRowsOf(t, s, voucher)))
		replay, err := s.CreateManagedSeckillOrder(context.Background(), snap)
		if err != nil || replay.ID != first.ID || replay.Quote == nil || replay.Quote.Version != 2 {
			t.Fatalf("terminal replay status=%d: %+v err=%v", status, replay, err)
		}
		if quoteRowCount(t, s, voucher) != quotes || int64(len(deadlineRowsOf(t, s, voucher))) != tasks {
			t.Fatalf("terminal replay status=%d wrote quote/task history", status)
		}
	}
}

func TestRefreshQuoteRejectsCorruptOriginAndHistory(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	createPromotionOrder(t, s, f)
	for name, damage := range map[string]string{
		"origin-price":   "UPDATE mall_order_origins SET ordinary_price_cent=ordinary_price_cent+1 WHERE order_no=?",
		"origin-window":  "UPDATE mall_order_origins SET end_at_ms=end_at_ms+1 WHERE order_no=?",
		"current-absent": "UPDATE mall_orders SET current_quote_version=9 WHERE order_no=?",
		"quote-phase":    "UPDATE mall_order_quotes SET price_phase='bogus' WHERE order_no=?",
		"quote-amount":   "UPDATE mall_order_quotes SET amount_cent=0 WHERE order_no=?",
	} {
		t.Run(name, func(t *testing.T) {
			owned := managedTestStore(t)
			of := newManagedFixture(t, owned, typeGeneral, 0, 0)
			oord, _ := createPromotionOrder(t, owned, of)
			if err := owned.db.Exec(damage, oord.OrderNo).Error; err != nil {
				t.Fatal(err)
			}
			err := owned.db.Transaction(func(tx *gorm.DB) error {
				_, _, e := owned.RefreshQuoteTx(context.Background(), tx, oord.OrderNo, time.UnixMilli(of.deadline()))
				return e
			})
			if err == nil {
				t.Fatal("corrupt anchor accepted")
			}
			if quoteRowCount(t, owned, oord.OrderNo) != 1 || managedOrderOf(t, owned, oord.OrderNo).Status != orderStatusCreated {
				t.Fatal("corrupt anchor refresh wrote state")
			}
		})
	}
}

func TestRefreshQuoteTerminalOrdersNeverReprice(t *testing.T) {
	for _, status := range []int8{orderStatusPaid, orderStatusFulfilled, orderStatusRefunded, orderStatusClosed} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			s := managedTestStore(t)
			f := newManagedFixture(t, s, typeGeneral, 0, 0)
			ord, _ := createPromotionOrder(t, s, f)
			closedAt := time.UnixMilli(f.deadline()).Add(time.Hour)
			if err := s.db.Exec("UPDATE mall_orders SET status=?,closed_reason=?,closed_at=? WHERE order_no=?", status, closedReasonTimeout, closedAt, ord.OrderNo).Error; err != nil {
				t.Fatal(err)
			}
			// A later activity state4 must not revive or rewrite the accepted quote.
			if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=4 WHERE id=?", f.activityID).Error; err != nil {
				t.Fatal(err)
			}
			q, tr := refresh(t, s, ord.OrderNo, closedAt.Add(time.Hour))
			if tr.Repriced || tr.Closed || q.Version != 1 || q.Phase != "promotion" {
				t.Fatalf("terminal refreshed=%+v %+v", q, tr)
			}
			if len(closedEventsOf(t, s, ord.OrderNo)) != 0 || quoteRowCount(t, s, ord.OrderNo) != 1 {
				t.Fatal("terminal refresh wrote history/events")
			}
		})
	}
}

func TestRefreshQuoteRejectsMissingAnchorAndCorruptNow(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	for name, now := range map[string]time.Time{"zero": {}, "pre-epoch": time.UnixMilli(-1)} {
		t.Run(name, func(t *testing.T) {
			err := s.db.Transaction(func(tx *gorm.DB) error {
				_, _, e := s.RefreshQuoteTx(context.Background(), tx, ord.OrderNo, now)
				return e
			})
			if err == nil {
				t.Fatal("invalid now accepted")
			}
		})
	}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		_, _, e := s.RefreshQuoteTx(context.Background(), nil, ord.OrderNo, time.Now())
		return e
	}); err == nil {
		t.Fatal("nil transaction accepted")
	}
	legacy := genOrderNo()
	f.vouchers = append(f.vouchers, legacy)
	if err := s.db.Exec("INSERT INTO mall_orders (order_no,tenant_id,status,amount_cent,idem_key,kind,created_at,updated_at) VALUES (?,1,1,100,?,2,NOW(3),NOW(3))", legacy, "task6a-legacy").Error; err != nil {
		t.Fatal(err)
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		_, _, e := s.RefreshQuoteTx(context.Background(), tx, legacy, time.Now())
		return e
	})
	if err == nil {
		t.Fatal("legacy order without origin refreshed")
	}
}

func TestRefreshQuoteSerializesOnGoodsLockAgainstEarlierStop(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	early := time.UnixMilli(f.deadline()).Add(-10 * time.Minute)

	other := openOrderTestStore(t)
	other.managedQuotes = true
	other.rocketMQTasks = true
	started := make(chan struct{})
	var once sync.Once
	if err := other.db.Callback().Query().Before("gorm:query").Register("task6a-goods-attempt", func(tx *gorm.DB) {
		if tx.Statement.Table == "goods" {
			once.Do(func() { close(started) })
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.db.Callback().Query().Remove("task6a-goods-attempt") })

	tx := s.db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	if _, err := mallsale.LockGoods(tx, []uint64{f.goodsID}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Exec("UPDATE seckill_activities SET promotion_state=3,status=3,stop_at_ms=?,effective_deadline_ms=?,promotion_version=2 WHERE id=?", early.UnixMilli(), early.UnixMilli(), f.activityID).Error; err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	type result struct {
		q  Quote
		tr QuoteTransition
		e  error
	}
	done := make(chan result, 1)
	go func() {
		var out result
		out.e = other.db.Transaction(func(tx2 *gorm.DB) error {
			var e error
			out.q, out.tr, e = other.RefreshQuoteTx(context.Background(), tx2, ord.OrderNo, early.Add(time.Minute))
			return e
		})
		done <- out
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		tx.Rollback()
		t.Fatal("refresh never attempted goods lock")
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-done:
		if out.e != nil {
			t.Fatal(out.e)
		}
		if out.q.Version != 2 || out.q.Phase != "ordinary" || !out.q.PaymentDeadline.Equal(early.Add(30*time.Minute)) {
			t.Fatalf("winner did not serialize after earlier stop: %+v", out.q)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not finish")
	}
}

// ---------------------------------------------------------------------------
// ApplyOrderDeadline

func TestApplyOrderDeadlineUsesCurrentSQLDeadline(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	D := time.UnixMilli(f.deadline())
	// Version 1 wake with a now still inside the promotion window: zero change.
	if err := s.ApplyOrderDeadline(context.Background(), ord.OrderNo, 1, D.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if q := quoteOf(t, s, ord.OrderNo, 1); q.Phase != "promotion" || quoteRowCount(t, s, ord.OrderNo) != 1 {
		t.Fatalf("early wake changed quote: %+v", q)
	}
	// At D: reprice to ordinary once.
	if err := s.ApplyOrderDeadline(context.Background(), ord.OrderNo, 1, D); err != nil {
		t.Fatal(err)
	}
	if q := quoteOf(t, s, ord.OrderNo, 2); q.Phase != "ordinary" || q.AmountCent != f.ordinary {
		t.Fatalf("deadline wake=%+v", q)
	}
	// Stale version 1 wake cannot add a version or extend the deadline.
	if err := s.ApplyOrderDeadline(context.Background(), ord.OrderNo, 1, D.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if quoteRowCount(t, s, ord.OrderNo) != 2 {
		t.Fatal("stale wake added a version")
	}
	// A future version is rejected before committing any refresh.
	if err := s.ApplyOrderDeadline(context.Background(), ord.OrderNo, 99, D.Add(30*time.Minute)); !errors.Is(err, ErrQuoteFutureVersion) {
		t.Fatalf("future version err=%v", err)
	}
	if quoteRowCount(t, s, ord.OrderNo) != 2 || managedOrderOf(t, s, ord.OrderNo).Status != orderStatusCreated {
		t.Fatal("future version committed a refresh")
	}
	// Final deadline closes via SQL D+30, not via message processing time.
	if err := s.ApplyOrderDeadline(context.Background(), ord.OrderNo, 2, D.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if row := managedOrderOf(t, s, ord.OrderNo); row.Status != orderStatusClosed || row.ClosedReason != closedReasonTimeout {
		t.Fatalf("not closed at final deadline: %+v", row)
	}
}

func TestCreateManagedConcurrentDuplicateAcceptance(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(-time.Minute) }
	accepted := f.start.Add(time.Minute)
	voucher := genOrderNo()
	snap := f.snapshot(voucher, "seckill.reservation:"+voucher, accepted)
	// Both racers complete the lock-free absence pre-read before either locks
	// goods, so the loser reaches INSERT with a stale "absent" snapshot and must
	// take the committed-winner reread path.
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	var gated int32
	if err := s.db.Callback().Query().After("gorm:query").Register("task6a-absence-gate", func(tx *gorm.DB) {
		if tx.Statement.Table == "mall_orders" && !strings.Contains(tx.Statement.SQL.String(), "FOR UPDATE") {
			if atomic.AddInt32(&gated, 1) <= 2 {
				arrived <- struct{}{}
				<-release
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Callback().Query().Remove("task6a-absence-gate") })
	var wg sync.WaitGroup
	results := make([]*Order, 2)
	errs := make([]error, 2)
	for n := 0; n < 2; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			results[n], errs[n] = s.CreateManagedSeckillOrder(context.Background(), snap)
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
	for n, err := range errs {
		if err != nil || results[n] == nil || results[n].OrderNo != voucher || results[n].Quote == nil || results[n].Quote.Version != 1 {
			t.Fatalf("racer %d=%+v err=%v", n, results[n], err)
		}
	}
	if results[0].ID != results[1].ID || quoteRowCount(t, s, voucher) != 1 {
		t.Fatalf("duplicate acceptance created rows: %+v", results)
	}
	var origins, orders int64
	if err := s.db.Table("mall_order_origins").Where("order_no=?", voucher).Count(&origins).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Table("mall_orders").Where("order_no=?", voucher).Count(&orders).Error; err != nil {
		t.Fatal(err)
	}
	if origins != 1 || orders != 1 {
		t.Fatalf("origins=%d orders=%d", origins, orders)
	}
}

func TestRefreshQuoteFromPromotionStraightToClosedAtFinalDeadline(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	ord, _ := createPromotionOrder(t, s, f)
	D := time.UnixMilli(f.deadline())
	// A first adjudication that lands exactly on D+30m must append the single
	// ordinary quote AND close in the same transaction (no payable window left).
	q, tr := refresh(t, s, ord.OrderNo, D.Add(30*time.Minute))
	if !tr.Repriced || !tr.Closed || q.Version != 2 || q.Phase != "ordinary" || q.AmountCent != f.ordinary {
		t.Fatalf("straight-to-closed=%+v %+v", q, tr)
	}
	if quoteRowCount(t, s, ord.OrderNo) != 2 {
		t.Fatalf("quote history=%d", quoteRowCount(t, s, ord.OrderNo))
	}
	row := managedOrderOf(t, s, ord.OrderNo)
	if row.Status != orderStatusClosed || row.ClosedReason != closedReasonTimeout || row.CurrentQuoteVersion != 2 {
		t.Fatalf("order row=%+v", row)
	}
	events := closedEventsOf(t, s, ord.OrderNo)
	if len(events) != 1 || events[0].EventID != fmt.Sprintf("order.closed:%s:2", ord.OrderNo) {
		t.Fatalf("close events=%+v", events)
	}
}

func TestCreateManagedRejectsAcceptanceOutsideLockedWindow(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	// A later manual stop makes D earlier than the origin end; acceptance must be
	// before that locked D even when the snapshot's own window would allow it.
	stop := f.end.Add(-10 * time.Minute)
	if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=3,status=3,stop_at_ms=?,effective_deadline_ms=?,promotion_version=2 WHERE id=?", stop.UnixMilli(), stop.UnixMilli(), f.activityID).Error; err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return stop.Add(time.Hour) }
	snap := f.snapshot(genOrderNo(), "seckill.reservation:w", stop.Add(time.Minute))
	if _, err := s.CreateManagedSeckillOrder(context.Background(), snap); err == nil {
		t.Fatal("acceptance after locked D accepted")
	}
	// Locked price drift from the frozen prepare is also refused.
	if err := s.db.Exec("UPDATE seckill_activities SET stop_at_ms=0,effective_deadline_ms=?,promotion_state=2,status=2,promotion_version=1 WHERE id=?", f.end.UnixMilli(), f.activityID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("UPDATE seckill_activities SET ordinary_price_cent=ordinary_price_cent+1 WHERE id=?", f.activityID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateManagedSeckillOrder(context.Background(), f.snapshot(genOrderNo(), "seckill.reservation:v", f.start.Add(time.Minute))); err == nil {
		t.Fatal("drifted locked ordinary price accepted")
	}
}

func TestCreateManagedRollbackKeepsOutboxAndDeadlines(t *testing.T) {
	s := managedTestStore(t)
	f := newManagedFixture(t, s, typeGeneral, 0, 0)
	s.now = func() time.Time { return time.UnixMilli(f.deadline()).Add(-time.Minute) }
	injected := errors.New("task6a injected deadline failure")
	if err := s.db.Callback().Create().Before("gorm:create").Register("task6a-fail-deadline", func(tx *gorm.DB) {
		if tx.Statement.Table == "mall_deadline_tasks" {
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Callback().Create().Remove("task6a-fail-deadline") })
	voucher := genOrderNo()
	f.vouchers = append(f.vouchers, voucher)
	if _, err := s.CreateManagedSeckillOrder(context.Background(), f.snapshot(voucher, "seckill.reservation:"+voucher, f.start.Add(time.Minute))); !errors.Is(err, injected) {
		t.Fatalf("deadline failure not returned: %v", err)
	}
	for _, check := range []string{"mall_orders", "mall_order_origins", "mall_order_quotes", "mall_deadline_tasks"} {
		var n int64
		if err := s.db.Table(check).Where("order_no=?", voucher).Count(&n).Error; err != nil || n != 0 {
			t.Fatalf("%s not rolled back: %d %v", check, n, err)
		}
	}
	var outbox int64
	if err := s.db.Table("mall_message_outbox").Where("aggregate_id=?", voucher).Count(&outbox).Error; err != nil || outbox != 0 {
		t.Fatalf("outbox not rolled back: %d %v", outbox, err)
	}
}

// ---------------------------------------------------------------------------
// ValidateQuoteSchema

func TestValidateQuoteSchema(t *testing.T) {
	s := managedTestStore(t)
	if err := s.ValidateQuoteSchema(context.Background()); err != nil {
		t.Fatalf("fresh authoritative schema rejected: %v", err)
	}
	for _, tc := range []struct {
		name        string
		managed, mq bool
	}{{"managed-off", false, true}, {"mq-off", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			off := &Store{db: s.db, managedQuotes: tc.managed, rocketMQTasks: tc.mq}
			if err := off.ValidateQuoteSchema(context.Background()); err == nil {
				t.Fatal("validator ran without explicit flags")
			}
		})
	}
	mutations := map[string]string{
		"column-type":      "ALTER TABLE mall_orders MODIFY current_quote_version BIGINT NOT NULL DEFAULT 0",
		"column-default":   "ALTER TABLE payment_records ALTER COLUMN quote_version SET DEFAULT 1",
		"origin-collation": "ALTER TABLE mall_order_origins MODIFY order_no VARCHAR(21) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"quote-collation":  "ALTER TABLE mall_order_quotes MODIFY price_phase VARCHAR(16) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"missing-index":    "ALTER TABLE mall_order_quotes DROP INDEX idx_payment_deadline",
		"nullable":         "ALTER TABLE mall_order_origins MODIFY event_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NULL",
		"table-collation":  "ALTER TABLE mall_order_origins CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci",
	}
	for name, mutation := range mutations {
		t.Run(name, func(t *testing.T) {
			// A fresh owned schema per mutation so each validator sees only its
			// own incompatibility (no shared fixture drift).
			owned := deliveryOrderStore(t)
			owned.managedQuotes, owned.rocketMQTasks = true, true
			if err := owned.ValidateQuoteSchema(context.Background()); err != nil {
				t.Fatalf("fresh schema rejected: %v", err)
			}
			if err := owned.db.Exec(mutation).Error; err != nil {
				t.Fatal(err)
			}
			if err := owned.ValidateQuoteSchema(context.Background()); err == nil {
				t.Fatal("incompatible quote schema accepted")
			}
		})
	}
}

// C2: a uk_* dropped and recreated as a plain KEY with the same ordered columns
// must be rejected. Uniqueness is the DB backstop for replay/append-only; a
// column-only comparison would silently accept a non-unique index.
func TestValidateQuoteSchemaRejectsNonUniqueKey(t *testing.T) {
	for name, mutation := range map[string]string{
		"uk_event_id":      "ALTER TABLE mall_order_origins DROP INDEX uk_event_id, ADD KEY uk_event_id (event_id)",
		"uk_order_no":      "ALTER TABLE mall_order_origins DROP INDEX uk_order_no, ADD KEY uk_order_no (order_no)",
		"uk_order_version": "ALTER TABLE mall_order_quotes DROP INDEX uk_order_version, ADD KEY uk_order_version (order_no,quote_version)",
	} {
		t.Run(name, func(t *testing.T) {
			owned := deliveryOrderStore(t)
			owned.managedQuotes, owned.rocketMQTasks = true, true
			if err := owned.ValidateQuoteSchema(context.Background()); err != nil {
				t.Fatalf("fresh schema rejected: %v", err)
			}
			if err := owned.db.Exec(mutation).Error; err != nil {
				t.Fatal(err)
			}
			// Prove the mutation really produced a non-unique index with the exact
			// expected columns, so the rejection below is about uniqueness only.
			var nonUnique int
			if err := owned.db.Raw("SELECT MAX(non_unique) FROM information_schema.statistics WHERE table_schema=DATABASE() AND index_name=? AND (table_name='mall_order_origins' OR table_name='mall_order_quotes')", name).Scan(&nonUnique).Error; err != nil {
				t.Fatal(err)
			}
			if nonUnique != 1 {
				t.Fatalf("%s not recreated as non-unique (non_unique=%d)", name, nonUnique)
			}
			if err := owned.ValidateQuoteSchema(context.Background()); err == nil {
				t.Fatal("non-unique key with identical columns accepted")
			}
		})
	}
	// A plain KEY with the same name but different columns stays rejected, and a
	// correctly restored unique key passes again (no sticky state).
	owned := deliveryOrderStore(t)
	owned.managedQuotes, owned.rocketMQTasks = true, true
	if err := owned.db.Exec("ALTER TABLE mall_order_origins DROP INDEX uk_event_id, ADD KEY uk_event_id (order_no)").Error; err != nil {
		t.Fatal(err)
	}
	if err := owned.ValidateQuoteSchema(context.Background()); err == nil {
		t.Fatal("wrong-column key accepted")
	}
	if err := owned.db.Exec("ALTER TABLE mall_order_origins DROP INDEX uk_event_id, ADD UNIQUE KEY uk_event_id (event_id)").Error; err != nil {
		t.Fatal(err)
	}
	if err := owned.ValidateQuoteSchema(context.Background()); err != nil {
		t.Fatalf("restored unique key rejected: %v", err)
	}
	// A unique index with a prefix (sub_part) is not the full-column backstop.
	if err := owned.db.Exec("ALTER TABLE mall_order_origins DROP INDEX uk_order_no, ADD UNIQUE KEY uk_order_no (order_no(4))").Error; err != nil {
		t.Fatal(err)
	}
	if err := owned.ValidateQuoteSchema(context.Background()); err == nil {
		t.Fatal("prefix unique key accepted")
	}
}
