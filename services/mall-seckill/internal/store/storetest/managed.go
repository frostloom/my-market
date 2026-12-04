package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/redis/go-redis/v9"
)

// ManagedFixture is one fully accepted policy2 source: configured+prepared
// activity, untouched allocation, the immutable event and its durable create
// intent. Task9's public producer stays frozen; fixtures seed the accepted
// facts explicitly (accepted reserve/sold counters belong to the caller).
type ManagedFixture struct {
	Activity   *store.ActivityRow
	Allocation store.AllocationRow
	Event      seckill.OrderEvent
	OutboxID   uint64
	Prepare    seckill.ManagedPrepare
	Redis      *redis.Client
}

// SeedManagedIntent configures and prepares a managed promotion, then writes one
// accepted policy2 event plus its pending create-order intent. It never calls the
// public admission path (Buy/Persist) and never reserves inventory.
func SeedManagedIntent(t *testing.T, s *store.Store, rdb *redis.Client, goodsID uint64, typ, limited, stock int, quantity int32, tenant uint64, voucher string, acceptedAt time.Time) ManagedFixture {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,orig_price_cent,face_value_cent,bonus_cent,stock,limited,on_sale) VALUES (?,?,0,'managed',100,999,200,10,?,?,1)", goodsID, typ, stock, limited).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	row, err := s.ConfigurePromotion(context.Background(), goodsID, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: quantity, StartAt: now.Add(-5 * time.Minute), EndAt: now.Add(time.Hour)}, "merchant")
	if err != nil {
		t.Fatalf("configure managed promotion: %v", err)
	}
	s.SetPromotionRedis(rdb)
	if err := s.PreparePromotion(context.Background(), row.ID); err != nil {
		t.Fatalf("prepare managed promotion: %v", err)
	}
	activity, err := s.GetActivity(context.Background(), row.ID)
	if err != nil || activity == nil {
		t.Fatalf("load managed activity: %+v %v", activity, err)
	}
	var allocation store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&allocation).Error; err != nil {
		t.Fatal(err)
	}
	prepare := LoadManagedPrepare(t, s, row.ID)
	ev := seckill.OrderEvent{
		Voucher: voucher, ActivityID: activity.ID, TenantID: tenant, GoodsID: goodsID,
		PriceCent: prepare.PriceCent, FaceCent: prepare.FaceCent, BonusCent: prepare.BonusCent, ItemType: prepare.ItemType,
		CreatedAtMs: acceptedAt.Truncate(time.Millisecond).UnixMilli(),
		EventID:     "seckill.reservation:" + voucher, TransportVersion: seckill.TransportRocketMQ, PolicyVersion: seckill.PolicyPromotionDeadline,
		OrdinaryPriceCent: prepare.OrdinaryPriceCent, DiscountDeadlineMs: prepare.EndAtMs,
		AllocationID: allocation.ID, PromotionVersion: prepare.PromotionVersion,
		StartAtMs: prepare.StartAtMs, EndAtMs: prepare.EndAtMs,
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,next_run_at) VALUES (?,1,?,?)", voucher, string(raw), acceptedAt).Error; err != nil {
		t.Fatal(err)
	}
	var outboxID uint64
	if err := s.DB().Raw("SELECT id FROM seckill_outbox WHERE voucher_no=? AND kind=1", voucher).Scan(&outboxID).Error; err != nil {
		t.Fatal(err)
	}
	return ManagedFixture{Activity: activity, Allocation: allocation, Event: ev, OutboxID: outboxID, Prepare: prepare, Redis: rdb}
}

// AcceptManagedTicket inserts the persisted pending ticket and the accepted
// reserve/sold facts. sold_stock means "accepted, not yet timed out".
func (f ManagedFixture) AcceptManagedTicket(t *testing.T, s *store.Store) {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status,created_at) VALUES (?,?,?,?,?)",
		f.Event.Voucher, f.Activity.ID, f.Event.TenantID, store.SeckillPendingPayment, time.UnixMilli(f.Event.CreatedAtMs)).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE mall_inventory_allocations SET reserved=reserved+1 WHERE id=?", f.Allocation.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_activities SET sold_stock=sold_stock+1 WHERE id=?", f.Activity.ID).Error; err != nil {
		t.Fatal(err)
	}
	// The accepted reservation already deducted one unit from the managed Redis
	// stock key (Task9's public Reserve does this; the fixture mirrors it).
	if f.Redis != nil {
		if err := f.Redis.Decr(context.Background(), seckill.StockKey(f.Activity.ID)).Err(); err != nil {
			t.Fatal(err)
		}
	}
}

// ManagedVoucher builds a syntactically valid seckill voucher with a unique
// sequence so parallel fixtures cannot collide.
func ManagedVoucher(seq int) string { return fmt.Sprintf("M20261201120000%06d", seq) }

// LoadManagedPrepare decodes the durable prepare intent for one activity.
func LoadManagedPrepare(t *testing.T, s *store.Store, activityID uint64) seckill.ManagedPrepare {
	t.Helper()
	var raw []byte
	if err := s.DB().Raw("SELECT payload_raw FROM mall_message_outbox WHERE event_id=?", fmt.Sprintf("promotion.prepare:%d:1", activityID)).Row().Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var p store.PreparePayload
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if p.ActivityID != activityID {
		t.Fatalf("prepare intent activity=%d want=%d", p.ActivityID, activityID)
	}
	return seckill.ManagedPrepare{
		ActivityID: p.ActivityID, GoodsID: p.GoodsID, PriceCent: p.SeckillPriceCent,
		FaceCent: p.FaceCent, BonusCent: p.BonusCent, ItemType: p.ItemType,
		StartAtMs: p.StartAtMs, EndAtMs: p.EndAtMs, AllocationID: p.AllocationID,
		AllocationSource: p.AllocationSource, Total: uint64(p.Quantity), PromotionVersion: p.PromotionVersion,
		OrdinaryPriceCent: p.OrdinaryPriceCent, EffectiveDeadlineMs: p.EffectiveDeadlineMs,
	}
}
