package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/quota"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

func TestTask5aConfigureAllocation(t *testing.T) {
	for _, c := range []struct {
		name                      string
		typ, limited, stock, want int
	}{
		{"general_even_unlimited_flag", 1, 0, 20, 13}, {"limited_recharge", 2, 1, 20, 13}, {"unlimited_recharge", 2, 0, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, r, clean := storetest.New(t)
			defer clean()
			if e := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,orig_price_cent,face_value_cent,stock,limited,on_sale) VALUES (9551,?,0,'promotion',100,999,200,?,?,1)", c.typ, c.stock, c.limited).Error; e != nil {
				t.Fatal(e)
			}
			now := time.Now().Truncate(time.Millisecond)
			row, e := s.ConfigurePromotion(context.Background(), 9551, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: 7, StartAt: now.Add(-time.Second), EndAt: now.Add(time.Hour)}, "merchant")
			if e != nil {
				t.Fatalf("configure: %v", e)
			}
			var stock, mode int
			var version, active uint64
			if e := s.DB().Table("goods").Select("stock,sale_mode,sale_mode_version,active_promotion_id").Where("id=9551").Row().Scan(&stock, &mode, &version, &active); e != nil {
				t.Fatal(e)
			}
			if stock != c.want || mode != 1 || version != 1 || active != row.ID {
				t.Fatalf("stock/mode/version/active=%d/%d/%d/%d", stock, mode, version, active)
			}
			var a struct {
				Total, Reserved, Sold, Returned uint64
				Source                          string
				Version                         uint64
			}
			if e := s.DB().Table("mall_inventory_allocations").Where("activity_id=?", row.ID).Take(&a).Error; e != nil {
				t.Fatal(e)
			}
			source := "finite_goods"
			if c.typ == 2 && c.limited == 0 {
				source = "unlimited"
			}
			if a.Total != 7 || a.Reserved+a.Sold+a.Returned != 0 || a.Source != source || a.Version != 1 {
				t.Fatalf("allocation=%+v", a)
			}
			var intent struct {
				EventID, EventType, Topic, AggregateID string
				SchemaVersion                          uint32
				AggregateVersion                       uint64
				PayloadRaw                             []byte
				Payload                                string
				Status                                 int
				DeliverAt                              int64
			}
			if e := s.DB().Table("mall_message_outbox").Where("aggregate_id=? AND event_type=?", row.ID, "promotion.prepare").Take(&intent).Error; e != nil {
				t.Fatal(e)
			}
			if intent.EventType != "promotion.prepare" || intent.Topic != "mall_seckill_orders_v2" || intent.Status != 1 || intent.DeliverAt != 0 || intent.SchemaVersion != 1 || intent.AggregateVersion != 1 {
				t.Fatalf("intent=%+v", intent)
			}
			var p map[string]json.RawMessage
			if e := json.Unmarshal(intent.PayloadRaw, &p); e != nil {
				t.Fatal(e)
			}
			for _, k := range []string{"schema_version", "activity_id", "goods_id", "allocation_id", "allocation_source", "quantity", "ordinary_price_cent", "seckill_price_cent", "start_at_ms", "end_at_ms", "effective_deadline_ms", "promotion_version", "item_type", "face_cent", "bonus_cent", "operator"} {
				if _, ok := p[k]; !ok {
					t.Errorf("missing payload %s", k)
				}
			}
			if string(p["ordinary_price_cent"]) != "100" {
				t.Fatalf("ordinary snapshot must not use orig: %s", p["ordinary_price_cent"])
			}
			if _, e = s.Warmup(context.Background(), r, row.ID, now); e == nil {
				t.Fatal("legacy Warmup opened managed preparing")
			}
			if n, e := r.DBSize(context.Background()).Result(); e != nil || n != 0 {
				t.Fatalf("Redis must remain untouched: %d %v", n, e)
			}
		})
	}
}

func TestTask5aInvalidConfigurationRollback(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	base := store.PromotionConfig{SeckillPriceCent: 90, Quantity: 7, StartAt: now.Add(-time.Second), EndAt: now.Add(time.Hour)}
	for _, c := range []struct {
		name, sql, operator string
		expected            uint64
		edit                func(*store.PromotionConfig)
		code                mallerr.Code
	}{
		{name: "stale_version", expected: 1, code: mallerr.CodeIdempotencyConflict},
		{name: "version_overflow", sql: fmt.Sprintf("UPDATE goods SET sale_mode_version=%d WHERE id=9553", uint64(math.MaxUint64)), expected: math.MaxUint64, code: mallerr.CodeInvalidParam},
		{name: "negative_price", edit: func(c *store.PromotionConfig) { c.SeckillPriceCent = -1 }, code: mallerr.CodeInvalidParam},
		{name: "cash_ceiling", edit: func(c *store.PromotionConfig) { c.SeckillPriceCent = quota.MaxCashLua + 1 }, code: mallerr.CodeInvalidParam},
		{name: "above_current_not_orig", edit: func(c *store.PromotionConfig) { c.SeckillPriceCent = 101 }, code: mallerr.CodeInvalidParam},
		{name: "zero_quantity", edit: func(c *store.PromotionConfig) { c.Quantity = 0 }, code: mallerr.CodeInvalidParam},
		{name: "oversized_quantity", edit: func(c *store.PromotionConfig) { c.Quantity = 1000001 }, code: mallerr.CodeInvalidParam},
		{name: "same_time", edit: func(c *store.PromotionConfig) { c.StartAt = c.EndAt }, code: mallerr.CodeInvalidParam},
		{name: "expired", edit: func(c *store.PromotionConfig) { c.EndAt = now.Add(-time.Millisecond) }, code: mallerr.CodeInvalidParam},
		{name: "operator_control", operator: "merchant\n", code: mallerr.CodeInvalidParam},
		{name: "operator_bad_utf8", operator: string([]byte{255}), code: mallerr.CodeInvalidParam},
		{name: "offsale", sql: "UPDATE goods SET on_sale=0 WHERE id=9553", code: mallerr.CodeGoodsOffSale},
		{name: "insufficient_stock", sql: "UPDATE goods SET stock=6 WHERE id=9553", code: mallerr.CodeOutOfStock},
		{name: "unsupported_type", sql: "UPDATE goods SET type=3 WHERE id=9553", code: mallerr.CodeGoodsTypeNotAllowed},
		{name: "zero_credit", sql: "UPDATE goods SET type=2,face_value_cent=0,bonus_cent=0 WHERE id=9553", code: mallerr.CodeGoodsTypeNotAllowed},
		{name: "credit_overflow", sql: fmt.Sprintf("UPDATE goods SET type=2,face_value_cent=%d,bonus_cent=1 WHERE id=9553", quota.MaxCashLua), code: mallerr.CodeGoodsTypeNotAllowed},
		{name: "pointer_corruption", sql: "UPDATE goods SET sale_mode=1,active_promotion_id=999,sale_mode_version=1 WHERE id=9553", expected: 1, code: mallerr.CodeInternal},
		{name: "corrupt_recharge_limited", sql: "UPDATE goods SET type=2,face_value_cent=200,limited=2 WHERE id=9553", code: mallerr.CodeInternal},
		{name: "legacy_online", sql: "INSERT INTO seckill_activities (goods_id,seckill_price_cent,total_stock,start_at,end_at,status) VALUES (9553,50,10,NOW(3),DATE_ADD(NOW(3),INTERVAL 1 HOUR),2)", code: mallerr.CodeIdempotencyConflict},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, clean := storetest.New(t)
			defer clean()
			if e := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,orig_price_cent,stock,on_sale) VALUES (9553,1,0,'invalid',100,999,20,1)").Error; e != nil {
				t.Fatal(e)
			}
			if c.sql != "" {
				if e := s.DB().Exec(c.sql).Error; e != nil {
					t.Fatal(e)
				}
			}
			var before int
			if e := s.DB().Table("goods").Select("stock").Where("id=9553").Scan(&before).Error; e != nil {
				t.Fatal(e)
			}
			config := base
			if c.edit != nil {
				c.edit(&config)
			}
			op := c.operator
			if op == "" {
				op = "merchant"
			}
			_, e := s.ConfigurePromotion(context.Background(), 9553, c.expected, config, op)
			var business *mallerr.Error
			if !errors.As(e, &business) || business.Code != c.code {
				t.Fatalf("error=%v want=%s", e, c.code)
			}
			var after int
			s.DB().Table("goods").Select("stock").Where("id=9553").Scan(&after)
			if before != after {
				t.Fatalf("stock mutated %d→%d", before, after)
			}
			for _, table := range []string{"seckill_activities", "mall_inventory_allocations", "mall_message_outbox"} {
				var n int64
				want := int64(0)
				if table == "seckill_activities" && c.name == "legacy_online" {
					want = 1
				}
				if e := s.DB().Table(table).Count(&n).Error; e != nil || n != want {
					t.Fatalf("rollback %s=%d %v", table, n, e)
				}
			}
		})
	}
}

func TestTask511LegacyEndedPendingDrainBlocksConfiguration(t *testing.T) {
	for _, kind := range []string{"queued_ticket", "pending_payment_ticket", "pending_outbox"} {
		t.Run(kind, func(t *testing.T) {
			s, _, clean := storetest.New(t)
			defer clean()
			if e := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,stock) VALUES (9560,1,0,'ended legacy',100,20)").Error; e != nil {
				t.Fatal(e)
			}
			a := store.ActivityRow{GoodsID: 9560, PriceCent: 80, TotalStock: 10, StartAt: time.Now().Add(-time.Hour), EndAt: time.Now().Add(-time.Second), Status: 3}
			if e := s.DB().Create(&a).Error; e != nil {
				t.Fatal(e)
			}
			if kind == "pending_outbox" {
				if e := s.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES ('S20261130000000000001',2,?,1)", fmt.Sprintf(`{"activity_id":%d}`, a.ID)).Error; e != nil {
					t.Fatal(e)
				}
			} else {
				status := 1
				if kind == "pending_payment_ticket" {
					status = 2
				}
				if e := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES ('S20261130000000000001',?,9560,?)", a.ID, status).Error; e != nil {
					t.Fatal(e)
				}
			}
			_, e := s.ConfigurePromotion(context.Background(), 9560, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: 7, StartAt: time.Now().Add(-time.Second), EndAt: time.Now().Add(time.Hour)}, "merchant")
			var b *mallerr.Error
			if !errors.As(e, &b) || b.Code != mallerr.CodeIdempotencyConflict {
				t.Fatalf("ended legacy with %s accepted/error=%v", kind, e)
			}
			var g struct {
				Stock, SaleMode                    int
				SaleModeVersion, ActivePromotionID uint64
			}
			if e := s.DB().Table("goods").Where("id=9560").Take(&g).Error; e != nil {
				t.Fatal(e)
			}
			if g.Stock != 20 || g.SaleMode != 0 || g.SaleModeVersion != 0 || g.ActivePromotionID != 0 {
				t.Fatalf("blocked configure mutated goods=%+v", g)
			}
			for _, table := range []string{"seckill_activities", "mall_inventory_allocations", "mall_message_outbox"} {
				var n int64
				want := int64(0)
				if table == "seckill_activities" {
					want = 1
				}
				if e := s.DB().Table(table).Count(&n).Error; e != nil || n != want {
					t.Fatalf("blocked configure %s=%d want%d error=%v", table, n, want, e)
				}
			}
			persisted, e := s.GetActivity(context.Background(), a.ID)
			if e != nil || persisted.Status != 3 || persisted.PolicyVersion != 0 || persisted.AllocationID != 0 {
				t.Fatalf("legacy row changed=%+v %v", persisted, e)
			}
		})
	}
}

func TestTask5aPrepareWriteFailureRollsBackEverything(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	if e := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,stock) VALUES (9007199254740992,1,0,'invalid-id',100,20)").Error; e != nil {
		t.Fatal(e)
	}
	for _, id := range []uint64{0, 9007199254740992} {
		_, e := s.ConfigurePromotion(context.Background(), id, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: 7, StartAt: time.Now().Add(-time.Second), EndAt: time.Now().Add(time.Hour)}, "merchant")
		var b *mallerr.Error
		if !errors.As(e, &b) || b.Code != mallerr.CodeInvalidParam {
			t.Errorf("invalid ID %d error=%v", id, e)
		}
	}
	if e := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,stock) VALUES (9554,1,0,'rollback',100,20)").Error; e != nil {
		t.Fatal(e)
	}
	if e := s.DB().Exec("CREATE TRIGGER task5a_intent_fail BEFORE INSERT ON mall_message_outbox FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='owned injected intent failure'").Error; e != nil {
		t.Fatal(e)
	}
	_, e := s.ConfigurePromotion(context.Background(), 9554, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: 7, StartAt: time.Now().Add(-time.Second), EndAt: time.Now().Add(time.Hour)}, "merchant")
	if e == nil {
		t.Fatal("injected outbox failure accepted")
	}
	var g struct {
		Stock, SaleMode                    int
		SaleModeVersion, ActivePromotionID uint64
	}
	if e := s.DB().Table("goods").Where("id=9554").Take(&g).Error; e != nil {
		t.Fatal(e)
	}
	if g.Stock != 20 || g.SaleMode != 0 || g.SaleModeVersion != 0 || g.ActivePromotionID != 0 {
		t.Fatalf("rollback goods=%+v", g)
	}
	for _, table := range []string{"seckill_activities", "mall_inventory_allocations", "mall_message_outbox"} {
		var n int64
		if e := s.DB().Table(table).Count(&n).Error; e != nil || n != 0 {
			t.Fatalf("rollback %s=%d %v", table, n, e)
		}
	}
}

func TestTask5aDoubleConfigureOneWinner(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	if e := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,stock,on_sale) VALUES (9552,1,0,'concurrent',100,20,1)").Error; e != nil {
		t.Fatal(e)
	}
	config := store.PromotionConfig{SeckillPriceCent: 90, Quantity: 7, StartAt: time.Now().Add(-time.Second), EndAt: time.Now().Add(time.Hour)}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, e := s.ConfigurePromotion(context.Background(), 9552, 0, config, "merchant")
			results <- e
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	wins := 0
	for e := range results {
		if e == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("configure winners=%d want1", wins)
	}
	var stock int
	var n int64
	if e := s.DB().Table("goods").Select("stock").Where("id=9552").Scan(&stock).Error; e != nil {
		t.Fatal(e)
	}
	if stock != 13 {
		t.Fatalf("stock=%d", stock)
	}
	for _, table := range []string{"seckill_activities", "mall_inventory_allocations"} {
		if e := s.DB().Table(table).Count(&n).Error; e != nil || n != 1 {
			t.Fatalf("%s count=%d %v", table, n, e)
		}
	}
	// Configure also registers the natural deadline outbox in the same
	// transaction; the prepare intent remains exactly one.
	if e := s.DB().Table("mall_message_outbox").Where("event_type='promotion.prepare'").Count(&n).Error; e != nil || n != 1 {
		t.Fatalf("prepare intent count=%d %v", n, e)
	}
}
