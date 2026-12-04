package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/pkg/mallsale"
	"gorm.io/gorm/logger"
	"strings"
	"sync"
)

func task5aManagedFixture(t *testing.T, s *Store, id uint64, state, mode int8, deadline time.Time) uint64 {
	t.Helper()
	row := map[string]any{"goods_id": id, "seckill_price_cent": 90, "total_stock": 10, "start_at": deadline.Add(-time.Hour), "end_at": deadline, "policy_version": 2, "promotion_version": 1, "ordinary_price_cent": 100, "effective_deadline_ms": deadline.UnixMilli(), "promotion_state": state, "allocation_id": 1, "allocation_source": "finite_goods"}
	// Use SQL rather than map Create (GORM map INSERT may lack a model primary key).
	if e := s.db.Exec("INSERT INTO seckill_activities (goods_id,seckill_price_cent,total_stock,start_at,end_at,policy_version,promotion_version,ordinary_price_cent,effective_deadline_ms,promotion_state,allocation_id,allocation_source) VALUES (?,90,10,?,?,2,1,100,?,?,1,'finite_goods')", id, row["start_at"], deadline, deadline.UnixMilli(), state).Error; e != nil {
		t.Fatal(e)
	}
	var aid uint64
	if e := s.db.Table("seckill_activities").Select("id").Where("goods_id=?", id).Order("id DESC").Limit(1).Scan(&aid).Error; e != nil {
		t.Fatal(e)
	}
	if e := s.db.Exec("UPDATE goods SET sale_mode=?,sale_mode_version=1,active_promotion_id=? WHERE id=?", mode, aid, id).Error; e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if e := s.db.Exec("UPDATE goods SET sale_mode=0,sale_mode_version=0,active_promotion_id=0 WHERE id=?", id).Error; e != nil {
			t.Error(e)
		}
		if e := s.db.Exec("DELETE FROM seckill_activities WHERE id=?", aid).Error; e != nil {
			t.Error(e)
		}
	})
	return aid
}

// Original behavior RED used only sale_mode and all four paths bypassed it.
func TestTask5aPreparingBlocksFourOrdinaryPaths(t *testing.T) {
	s := openOrderTestStore(t)
	cleanupTenant(t, s, testTenantC)
	snapshotStock(t, s, 101, 201)
	deadline := time.Now().Truncate(time.Millisecond).Add(time.Hour)
	task5aManagedFixture(t, s, 101, 1, 1, deadline)
	task5aManagedFixture(t, s, 201, 1, 1, deadline)
	if e := s.db.Exec("INSERT INTO cart_items (tenant_id,goods_id,qty) VALUES (?,101,1)", testTenantC).Error; e != nil {
		t.Fatal(e)
	}
	var item cartRow
	if e := s.db.Where("tenant_id=? AND goods_id=101", testTenantC).First(&item).Error; e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	checks := []struct {
		name string
		run  func() error
	}{
		{"add", func() error { _, e := s.AddCart(ctx, testTenantC, 101, 1); return e }},
		{"patch", func() error { _, e := s.PatchCartQty(ctx, testTenantC, item.ID, 2); return e }},
		{"cart_checkout", func() error {
			_, e := s.CreateCartOrder(ctx, testTenantC, "task5a-cart", []Line{{GoodsID: 101, Qty: 1}})
			return e
		}},
		{"recharge_checkout", func() error { _, e := s.CreateRechargeOrder(ctx, testTenantC, 201, "task5a-recharge"); return e }},
	}
	for _, state := range []int8{1, 2} {
		mode := state
		if e := s.db.Exec("UPDATE seckill_activities SET promotion_state=? WHERE goods_id IN (101,201)", state).Error; e != nil {
			t.Fatal(e)
		}
		if e := s.db.Exec("UPDATE goods SET sale_mode=? WHERE id IN (101,201)", mode).Error; e != nil {
			t.Fatal(e)
		}
		for _, c := range checks {
			t.Run(fmt.Sprintf("state%d_%s", state, c.name), func(t *testing.T) {
				e := c.run()
				var b *mallerr.Error
				if !errors.As(e, &b) || b.Code != mallerr.CodeSeckillNotOpen {
					t.Fatalf("ordinary bypass/error=%v", e)
				}
			})
		}
	}
	var n int64
	if e := s.db.Table("mall_orders").Where("tenant_id=?", testTenantC).Count(&n).Error; e != nil || n != 0 {
		t.Fatalf("blocked path wrote orders=%d %v", n, e)
	}
	if _, e := s.PatchCartQty(ctx, testTenantC, item.ID, 0); e != nil {
		t.Fatalf("delete must remain allowed: %v", e)
	}
}

func TestTask5aNaturalDeadlineCheckout(t *testing.T) {
	s := openOrderTestStore(t)
	cleanupTenant(t, s, testTenantC)
	snapshotStock(t, s, 101, 201)
	deadline := time.Now().Truncate(time.Millisecond)
	bases := map[uint64]int64{}
	for _, id := range []uint64{101, 201} {
		g, e := s.GetGoodsRow(context.Background(), id)
		if e != nil {
			t.Fatal(e)
		}
		bases[id] = g.PriceCent
	}
	if e := s.db.Exec("UPDATE goods SET price_cent=130 WHERE id IN (101,201)").Error; e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		for id, price := range bases {
			if e := s.db.Exec("UPDATE goods SET price_cent=? WHERE id=?", price, id).Error; e != nil {
				t.Error(e)
			}
		}
	})
	task5aManagedFixture(t, s, 101, 2, 2, deadline)
	task5aManagedFixture(t, s, 201, 2, 2, deadline)
	s.now = func() time.Time { return deadline }
	t.Cleanup(func() { s.now = nil })
	before := stockOf(t, s, 101)
	ord, e := s.CreateCartOrder(context.Background(), testTenantC, "task5a-deadline-cart", []Line{{GoodsID: 101, Qty: 1}})
	if e != nil {
		t.Fatal(e)
	}
	base, e := s.GetGoodsRow(context.Background(), 101)
	if e != nil {
		t.Fatal(e)
	}
	if ord.AmountCent != base.PriceCent || stockOf(t, s, 101) != before-1 {
		t.Fatalf("expiry ordinary snapshot/stock=%+v", ord)
	}
	if ord.AmountCent != 130 || base.EffectivePriceCent != 130 {
		t.Fatalf("new ordinary used old activity snapshot100 instead of base130: %+v", ord)
	}
	if _, e := s.CreateRechargeOrder(context.Background(), testTenantC, 201, "task5a-deadline-recharge"); e != nil {
		t.Fatal(e)
	}
	if _, e := s.AddCart(context.Background(), testTenantC, 101, 1); e != nil {
		t.Fatal(e)
	}
	var line cartRow
	s.db.Where("tenant_id=?", testTenantC).Take(&line)
	if _, e := s.PatchCartQty(context.Background(), testTenantC, line.ID, 2); e != nil {
		t.Fatal(e)
	}
}

func TestTask5aCheckoutCurrentReadAfterModeChange(t *testing.T) {
	s := openOrderTestStore(t)
	cleanupTenant(t, s, testTenantC)
	snapshotStock(t, s, 101)
	deadline := time.Now().Truncate(time.Millisecond).Add(time.Hour)
	aid := task5aManagedFixture(t, s, 101, 1, 1, deadline)
	if e := s.db.Exec("UPDATE goods SET sale_mode=0,active_promotion_id=0 WHERE id=101").Error; e != nil {
		t.Fatal(e)
	}
	tx := s.db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	if _, e := mallsale.LockGoods(tx, []uint64{101}); e != nil {
		t.Fatal(e)
	}
	ch := make(chan error, 1)
	go func() {
		_, e := s.CreateCartOrder(context.Background(), testTenantC, "task5a-interleaved", []Line{{GoodsID: 101, Qty: 1}})
		ch <- e
	}()
	select {
	case e := <-ch:
		tx.Rollback()
		t.Fatalf("checkout ignored goods lock: %v", e)
	case <-time.After(40 * time.Millisecond):
	}
	if e := tx.Exec("UPDATE goods SET sale_mode=1,active_promotion_id=? WHERE id=101", aid).Error; e != nil {
		tx.Rollback()
		t.Fatal(e)
	}
	if e := tx.Commit().Error; e != nil {
		t.Fatal(e)
	}
	select {
	case e := <-ch:
		var b *mallerr.Error
		if !errors.As(e, &b) || b.Code != mallerr.CodeSeckillNotOpen {
			t.Fatalf("stale ordinary checkout: %v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("checkout did not finish")
	}
}

func TestTask5aRelayOnlyClaimsOwnedOrdinaryTopics(t *testing.T) {
	s := cleanMessageTasks(t)
	now := time.Now().Truncate(time.Millisecond)
	for i := 0; i < 15; i++ {
		typ, topic := "promotion.prepare", "mall_seckill_orders_v2"
		if i%3 == 1 {
			typ, topic = "promotion.stop", "mall_promotion_deadlines_v1"
		}
		if i%3 == 2 {
			typ, topic = "foreign.work", "another_service_v1"
		}
		if e := s.db.Exec("INSERT INTO mall_message_outbox (event_id,topic,event_type,schema_version,aggregate_id,aggregate_version,occurred_at_ms,payload_raw,payload,next_run_at,created_at,updated_at) VALUES (?,?,?,1,'1',1,?,?,'{}',?,?,?)", fmt.Sprintf("task5a-foreign-%d", i), topic, typ, now.UnixMilli(), []byte("{}"), int64(1), now.UnixMilli(), now.UnixMilli()).Error; e != nil {
			t.Fatal(e)
		}
	}
	enqueueMessage(t, s, messageEvent("task5a-owned-normal"), "mall_order_work_v1", time.Time{})
	sent := []string{}
	p := &fakePublisher{send: func(ctx context.Context, topic string, e mallmq.Envelope, at time.Time) error {
		sent = append(sent, e.EventID)
		return nil
	}}
	if e := s.RelayMessages(context.Background(), p, now, 1); e != nil {
		t.Fatal(e)
	}
	if len(sent) != 1 || sent[0] != "task5a-owned-normal" {
		t.Fatalf("foreign low IDs consumed bounded ordinary budget: %v", sent)
	}
	var changed int64
	if e := s.db.Table("mall_message_outbox").Where("event_id LIKE 'task5a-foreign-%' AND (status<>1 OR generation<>0 OR attempt_count<>0 OR lease_owner<>'' OR lease_until<>0)").Count(&changed).Error; e != nil || changed != 0 {
		t.Fatalf("foreign intent modified=%d %v", changed, e)
	}
}

type task511SQLCapture struct {
	logger.Interface
	mu      sync.Mutex
	queries []string
}

func (c *task511SQLCapture) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	q, _ := fc()
	c.mu.Lock()
	c.queries = append(c.queries, q)
	c.mu.Unlock()
}
func (c *task511SQLCapture) reset() { c.mu.Lock(); defer c.mu.Unlock(); c.queries = nil }
func (c *task511SQLCapture) goodsReads() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []string{}
	for _, q := range c.queries {
		lower := strings.ToLower(q)
		if strings.HasPrefix(lower, "select ") && (strings.Contains(lower, "from `goods`") || strings.Contains(lower, "from goods")) {
			out = append(out, q)
		}
	}
	return out
}

func TestTask511OrderLeanGoodsProjection(t *testing.T) {
	s := openOrderTestStore(t)
	ctx := context.Background()
	cleanupTenant(t, s, testTenantC)
	snapshotStock(t, s, 101, 201)
	// A large owned rich-text value proves reads must not deserialize a blob even
	// though the shared row deliberately retains Detail for the goods service.
	for _, id := range []uint64{101, 201} {
		var before *string
		if e := s.db.Table("goods").Select("detail").Where("id=?", id).Row().Scan(&before); e != nil {
			t.Fatal(e)
		}
		if e := s.db.Exec("UPDATE goods SET detail=? WHERE id=?", strings.Repeat("<p>owned detail</p>", 65536), id).Error; e != nil {
			t.Fatal(e)
		}
		id, before := id, before
		t.Cleanup(func() {
			if e := s.db.Exec("UPDATE goods SET detail=? WHERE id=?", before, id).Error; e != nil {
				t.Error(e)
			}
		})
	}
	capture := &task511SQLCapture{Interface: logger.Default.LogMode(logger.Silent)}
	original := s.db.Config.Logger
	s.db.Config.Logger = capture
	t.Cleanup(func() { s.db.Config.Logger = original })
	assertReads := func(t *testing.T, locking bool) {
		t.Helper()
		reads := capture.goodsReads()
		if len(reads) == 0 {
			t.Fatal("no captured goods SELECT")
		}
		locks := 0
		for _, q := range reads {
			lower := strings.ToLower(q)
			cols := strings.SplitN(lower, " from ", 2)[0]
			if strings.Contains(cols, "detail") || strings.Contains(cols, "select *") || strings.Contains(cols, "created_at") || strings.Contains(cols, "updated_at") {
				t.Errorf("hot path selected rich text/unneeded timestamps: %s", q)
			}
			for _, col := range []string{"price_cent", "stock", "sale_mode", "sale_mode_version", "active_promotion_id"} {
				if !strings.Contains(cols, col) {
					t.Errorf("required lean column %s missing: %s", col, q)
				}
			}
			if strings.Contains(lower, "for update") {
				locks++
			}
		}
		if locking && locks == 0 {
			t.Fatal("transaction path lacked goods FOR UPDATE")
		}
	}
	t.Run("GetGoodsRow", func(t *testing.T) {
		capture.reset()
		g, e := s.GetGoodsRow(ctx, 101)
		if e != nil {
			t.Fatal(e)
		}
		if g.Detail != nil || g.PriceCent != 499900 || g.Stock <= 0 || g.EffectiveMode != "ordinary" || g.EffectivePriceCent != g.PriceCent {
			t.Errorf("lean goods row=%+v", g)
		}
		assertReads(t, false)
	})
	t.Run("AddCart_and_loadCart", func(t *testing.T) {
		capture.reset()
		v, e := s.AddCart(ctx, testTenantC, 101, 1)
		if e != nil {
			t.Fatal(e)
		}
		if len(v.Items) != 1 || v.Items[0].Goods.Detail != nil || v.TotalCent != 499900 || v.Items[0].Goods.EffectiveMode != "ordinary" {
			t.Errorf("cart lean projection=%+v", v)
		}
		assertReads(t, true)
	})
	var line cartRow
	if e := s.db.Where("tenant_id=?", testTenantC).Take(&line).Error; e != nil {
		t.Fatal(e)
	}
	t.Run("PatchCart_and_loadCart", func(t *testing.T) {
		capture.reset()
		v, e := s.PatchCartQty(ctx, testTenantC, line.ID, 2)
		if e != nil {
			t.Fatal(e)
		}
		if len(v.Items) != 1 || v.Items[0].Qty != 2 || v.TotalCent != 999800 || v.Items[0].Goods.Detail != nil {
			t.Errorf("patch lean projection=%+v", v)
		}
		assertReads(t, true)
	})
	t.Run("GetCart", func(t *testing.T) {
		capture.reset()
		v, e := s.GetCart(ctx, testTenantC)
		if e != nil {
			t.Fatal(e)
		}
		if v.Items[0].Goods.Detail != nil {
			t.Error("cart loaded detail")
		}
		assertReads(t, false)
	})
	t.Run("MultiGoodsLeanLockEachIndependentQuery", func(t *testing.T) {
		capture.reset()
		tx := s.db.Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		defer tx.Rollback()
		rows, e := mallsale.LockGoodsLean(tx, []uint64{201, 101, 201})
		if e != nil {
			t.Fatal(e)
		}
		if len(rows) != 2 || rows[0].ID != 101 || rows[1].ID != 201 || rows[0].Detail != nil || rows[1].Detail != nil {
			t.Fatalf("lean ascending unique rows=%+v", rows)
		}
		assertReads(t, true)
		reads := capture.goodsReads()
		if len(reads) != 2 || !strings.Contains(reads[0], "id=101") || !strings.Contains(reads[1], "id=201") {
			t.Fatalf("independent ascending lock SELECTs=%v", reads)
		}
	})
	t.Run("CreateCartOrder", func(t *testing.T) {
		capture.reset()
		o, e := s.CreateCartOrder(ctx, testTenantC, "task511-lean-cart", []Line{{GoodsID: 101, Qty: 1}})
		if e != nil {
			t.Fatal(e)
		}
		if o.AmountCent != 499900 {
			t.Errorf("amount=%d", o.AmountCent)
		}
		assertReads(t, true)
	})
	t.Run("CreateRechargeOrder", func(t *testing.T) {
		capture.reset()
		o, e := s.CreateRechargeOrder(ctx, testTenantC, 201, "task511-lean-recharge")
		if e != nil {
			t.Fatal(e)
		}
		if o.AmountCent != 1000 {
			t.Errorf("amount=%d", o.AmountCent)
		}
		assertReads(t, true)
	})
	// The unmodified goods-detail path uses the full shared lock/read model.
	t.Run("GoodsDetailFullSharedProjection", func(t *testing.T) {
		capture.reset()
		tx := s.db.Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		defer tx.Rollback()
		rows, e := mallsale.LockGoods(tx, []uint64{101})
		if e != nil {
			t.Fatal(e)
		}
		if len(rows) != 1 || rows[0].Detail == nil || len(*rows[0].Detail) < 1000000 {
			t.Fatal("full goods projection lost rich-text detail")
		}
	})
}

// Ensure transactions lock IDs ascending before any managed activity/order row.
func TestTask5aMultiGoodsAscendingLocks(t *testing.T) {
	s := openOrderTestStore(t)
	cleanupTenant(t, s, testTenantC)
	snapshotStock(t, s, 101, 102)
	for i := 0; i < 2; i++ {
		if _, e := s.CreateCartOrder(context.Background(), testTenantC, fmt.Sprintf("task5a-sorted-%d", i), []Line{{GoodsID: 102, Qty: 1}, {GoodsID: 101, Qty: 1}}); e != nil {
			t.Fatal(e)
		}
	}
}
