package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/pkg/mallsale"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

// seedPromotion configures a managed finite promotion on an owned goods row and
// returns the configured activity.
func seedPromotion(t *testing.T, s *store.Store, goodsID uint64, typ, limited, stock int, quantity int32) *store.ActivityRow {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,orig_price_cent,face_value_cent,bonus_cent,stock,limited,on_sale) VALUES (?,?,0,'promotion',100,999,200,10,?,?,1)", goodsID, typ, stock, limited).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	row, err := s.ConfigurePromotion(context.Background(), goodsID, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: quantity, StartAt: now.Add(-time.Minute), EndAt: now.Add(time.Hour)}, "merchant")
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	return row
}

func goodsStock(t *testing.T, s *store.Store, id uint64) int {
	t.Helper()
	var stock int
	if err := s.DB().Table("goods").Select("stock").Where("id=?", id).Scan(&stock).Error; err != nil {
		t.Fatal(err)
	}
	return stock
}

func TestTask5bPrepareRequiresInjectedRedisAndActivates(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9601, 1, 0, 20, 7)
	// Without the explicit dependency the prepare fails closed and never touches Redis.
	if err := s.PreparePromotion(ctx, row.ID); !errors.Is(err, store.ErrPromotionNotReady) {
		t.Fatalf("missing Redis err=%v", err)
	}
	if n, err := r.DBSize(ctx).Result(); err != nil || n != 0 {
		t.Fatalf("prepare without dependency touched Redis: %d %v", n, err)
	}
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	activity, err := s.GetActivity(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if activity.PromotionState != 2 || activity.Status != 2 {
		t.Fatalf("activity not active: %+v", activity)
	}
	if got := r.HGet(ctx, seckill.MetaKey(row.ID), "status").Val(); got != "2" {
		t.Fatalf("redis status=%q", got)
	}
	if got := r.Get(ctx, seckill.StockKey(row.ID)).Val(); got != "7" {
		t.Fatalf("redis stock=%q", got)
	}
	var mode int
	if err := s.DB().Table("goods").Select("sale_mode").Where("id=?", 9601).Scan(&mode).Error; err != nil || mode != 2 {
		t.Fatalf("goods mode=%d err=%v", mode, err)
	}
	// Idempotent retry converges without resetting stock.
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatalf("prepare retry: %v", err)
	}
	if got := r.Get(ctx, seckill.StockKey(row.ID)).Val(); got != "7" {
		t.Fatalf("retry reset stock=%q", got)
	}
	// The legacy Warmup still refuses the managed row.
	if _, err := s.Warmup(ctx, r, row.ID, time.Now()); err == nil {
		t.Fatal("legacy warmup opened managed activity")
	}
}

func TestTask5bPrepareCrashKeepsGateClosedThenConverges(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9602, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	// Simulate a crash after the Redis prepare but before the SQL activation by
	// applying the Redis snapshot directly and leaving SQL preparing.
	payload, err := loadPrepareForTest(s, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seckill.PrepareManaged(ctx, r, payload); err != nil {
		t.Fatal(err)
	}
	if got := r.HGet(ctx, seckill.MetaKey(row.ID), "status").Val(); got != "1" {
		t.Fatalf("crashed prepare status=%q", got)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	if activity.PromotionState != 1 || activity.Status != 1 {
		t.Fatalf("SQL not preparing: %+v", activity)
	}
	// Retry converges: SQL active + Redis active, stock unchanged.
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatalf("converge retry: %v", err)
	}
	if got := r.HGet(ctx, seckill.MetaKey(row.ID), "status").Val(); got != "2" {
		t.Fatalf("converged status=%q", got)
	}
	if got := r.Get(ctx, seckill.StockKey(row.ID)).Val(); got != "7" {
		t.Fatalf("converge stock=%q", got)
	}
}

func TestTask5bPrepareUsesFrozenSnapshotNotCurrentGoods(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9603, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	// Later merchant edits to the goods fulfillment/price fields must not drift the
	// accepted prepare snapshot: the frozen payload is authoritative.
	if err := s.DB().Exec("UPDATE goods SET bonus_cent=11,price_cent=555 WHERE id=?", 9603).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatalf("prepare with later goods edits: %v", err)
	}
	if got := r.HGet(ctx, seckill.MetaKey(row.ID), "price_cent").Val(); got != "90" {
		t.Fatalf("frozen seckill price=%q", got)
	}
	if got := r.HGet(ctx, seckill.MetaKey(row.ID), "ordinary_price_cent").Val(); got != "100" {
		t.Fatalf("frozen ordinary price=%q", got)
	}
	if got := r.HGet(ctx, seckill.MetaKey(row.ID), "bonus_cent").Val(); got != "10" {
		t.Fatalf("frozen bonus=%q", got)
	}
	// A pointer that no longer targets this activity is still refused.
	if err := s.DB().Exec("UPDATE goods SET active_promotion_id=999 WHERE id=?", 9603).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.PreparePromotion(ctx, row.ID); !errors.Is(err, store.ErrPromotionRejected) {
		t.Fatalf("pointer drift err=%v", err)
	}
}

func TestTask5bStopReturnsUnusedBudgetOnce(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9604, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	if err := s.StopPromotion(ctx, row.ID, 1, now); err != nil {
		t.Fatalf("stop: %v", err)
	}
	// Unused 7 returns once to finite ordinary stock: 13+7=20.
	if got := goodsStock(t, s, 9604); got != 20 {
		t.Fatalf("stock after stop=%d", got)
	}
	var ret struct {
		Quantity    uint64
		Destination string
		Kind        int
	}
	if err := s.DB().Table("mall_inventory_returns").Where("kind=2").Take(&ret).Error; err != nil {
		t.Fatal(err)
	}
	if ret.Quantity != 7 || ret.Destination != "ordinary_goods" || ret.Kind != 2 {
		t.Fatalf("stop return=%+v", ret)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	if activity.PromotionState != 3 || activity.Status != 3 || activity.PromotionVersion != 2 {
		t.Fatalf("stopped activity=%+v", activity)
	}
	var mode int
	s.DB().Table("goods").Select("sale_mode").Where("id=?", 9604).Scan(&mode)
	if mode != 0 {
		t.Fatalf("goods mode after stop=%d", mode)
	}
	// Repeated stop with the same expected version is an idempotent no-op; stock
	// and ledger never grow.
	if err := s.StopPromotion(ctx, row.ID, 1, now.Add(time.Minute)); err != nil {
		t.Fatalf("repeat stop: %v", err)
	}
	if got := goodsStock(t, s, 9604); got != 20 {
		t.Fatalf("repeat stop stock=%d", got)
	}
	var count int64
	s.DB().Table("mall_inventory_returns").Where("kind=2").Count(&count)
	if count != 1 {
		t.Fatalf("repeat stop ledger rows=%d", count)
	}
	// A truly foreign expected version is an idempotency conflict and changes nothing.
	if err := s.StopPromotion(ctx, row.ID, 5, now); err == nil {
		t.Fatal("foreign stop version accepted")
	}
}

func TestStopPromotionEnqueuesOneCampaignEndCommand(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9614, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	var allocationID uint64
	if err := s.DB().Table("seckill_activities").Where("id=?", row.ID).Pluck("allocation_id", &allocationID).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	if err := s.StopPromotion(ctx, row.ID, 1, now); err != nil {
		t.Fatal(err)
	}
	if err := s.StopPromotion(ctx, row.ID, 1, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	var intents []struct {
		EventID, Topic, EventType, AggregateID string
		SchemaVersion, AggregateVersion        uint64
		OccurredAtMs                           int64
		PayloadRaw                             []byte
		Status, DeliverAt                      int64
	}
	if err := s.DB().Table("mall_message_outbox").
		Where("event_type=?", "seckill.campaign.end_requested").
		Find(&intents).Error; err != nil {
		t.Fatal(err)
	}
	if len(intents) != 1 {
		t.Fatalf("campaign-end intents=%d", len(intents))
	}
	got := intents[0]
	if got.EventID != fmt.Sprintf("seckill.campaign.end_requested:%d:2", row.ID) ||
		got.Topic != seckill.RocketMQTopic ||
		got.AggregateID != fmt.Sprint(row.ID) ||
		got.SchemaVersion != 2 ||
		got.AggregateVersion != 2 ||
		got.OccurredAtMs != now.UnixMilli() ||
		got.Status != 1 ||
		got.DeliverAt != 0 {
		t.Fatalf("intent=%+v", got)
	}
	var payload map[string]uint64
	if err := json.Unmarshal(got.PayloadRaw, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload) != 3 || payload["activity_id"] != row.ID || payload["allocation_id"] != allocationID || payload["promotion_version"] != 2 {
		t.Fatalf("payload=%v allocation=%d", payload, allocationID)
	}
}

func TestStopPromotionRollsBackWhenCampaignEndCannotBeEnqueued(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9616, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	stockBefore := goodsStock(t, s, 9616)
	if err := s.DB().Exec("CREATE TRIGGER test_campaign_end_fail BEFORE INSERT ON mall_message_outbox FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='owned campaign-end failure'").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.StopPromotion(ctx, row.ID, 1, time.Now()); err == nil {
		t.Fatal("stop succeeded without its durable campaign-end command")
	}
	activity, err := s.GetActivity(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if activity.PromotionState != mallsale.StateActive || activity.PromotionVersion != 1 {
		t.Fatalf("stop was not rolled back: %+v", activity)
	}
	if got := goodsStock(t, s, 9616); got != stockBefore {
		t.Fatalf("rolled-back stop changed stock=%d want=%d", got, stockBefore)
	}
	var returns int64
	if err := s.DB().Table("mall_inventory_returns").Where("kind=2").Count(&returns).Error; err != nil || returns != 0 {
		t.Fatalf("rolled-back stop returns=%d err=%v", returns, err)
	}
}

func TestTask5bStopUnlimitedKeepsLedgerOnly(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9605, 2, 0, 0, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.StopPromotion(ctx, row.ID, 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	var ret struct {
		Quantity    uint64
		Destination string
	}
	if err := s.DB().Table("mall_inventory_returns").Where("kind=2").Take(&ret).Error; err != nil {
		t.Fatal(err)
	}
	if ret.Quantity != 7 || ret.Destination != "unlimited" {
		t.Fatalf("unlimited stop return=%+v", ret)
	}
	if got := goodsStock(t, s, 9605); got != 0 {
		t.Fatalf("unlimited stop changed goods stock=%d", got)
	}
}

func TestTask5bStopBeforePrepareIsIdempotentCancel(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9606, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	// Stop a preparing activity that never materialized a Redis snapshot: the full
	// unused budget returns once and no Redis key is fabricated.
	if err := s.StopPromotion(ctx, row.ID, 1, time.Now()); err != nil {
		t.Fatalf("preparing cancel: %v", err)
	}
	if got := goodsStock(t, s, 9606); got != 20 {
		t.Fatalf("cancel stock=%d", got)
	}
	if r.Exists(ctx, seckill.MetaKey(row.ID)).Val() != 0 {
		t.Fatal("cancel fabricated managed snapshot")
	}
	var count int64
	s.DB().Table("mall_inventory_returns").Where("kind=2").Count(&count)
	if count != 1 {
		t.Fatalf("cancel ledger=%d", count)
	}
	// The prepare intent is now stale: a delayed prepare must not reopen.
	if err := s.PreparePromotion(ctx, row.ID); err == nil {
		t.Fatal("delayed prepare reopened cancelled activity")
	}
}

func TestTask5bStopPreservesLivePendingUnits(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9607, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	// One live Redis-only pending reservation plus one live SQL ticket reduce the
	// returned budget: only total - live is returned.
	ev := seckill.OrderEvent{Voucher: "M20261130000000000001", ActivityID: row.ID, TenantID: 7001, GoodsID: 9607, PriceCent: 90, ItemType: 1, CreatedAtMs: time.Now().UnixMilli()}
	raw := marshalEvent(t, ev)
	if err := r.HSet(ctx, seckill.PendingKey(row.ID), ev.Voucher, raw).Err(); err != nil {
		t.Fatal(err)
	}
	if err := r.HSet(ctx, seckill.BuyerKey(row.ID), "7001", ev.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	if err := r.Set(ctx, seckill.StockKey(row.ID), 5, 0).Err(); err != nil {
		t.Fatal(err)
	}
	ticket := store.SeckillOrderRow{VoucherNo: "M20261130000000000002", ActivityID: row.ID, TenantID: 7002, Status: store.SeckillPendingPayment}
	if err := s.DB().Create(&ticket).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.StopPromotion(ctx, row.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	// 7 total - 2 live = 5 returned to goods stock (13+5=18).
	if got := goodsStock(t, s, 9607); got != 18 {
		t.Fatalf("stock=%d want18", got)
	}
	// Live keys are retained, not dropped.
	if r.Exists(ctx, seckill.MetaKey(row.ID)).Val() != 1 || r.HLen(ctx, seckill.PendingKey(row.ID)).Val() != 1 {
		t.Fatal("stop dropped live keys")
	}
}

func TestTask5bStopBlocksOnUntrustedCensus(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9608, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	before, _ := s.GetActivity(ctx, row.ID)
	var allocBefore store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&allocBefore).Error; err != nil {
		t.Fatal(err)
	}
	// Corrupt the Redis stock value: the census cannot trust it, so stop must not
	// guess stock, must not return budget and must leave the gate closed.
	if err := r.Set(ctx, seckill.StockKey(row.ID), "not-a-number", 0).Err(); err != nil {
		t.Fatal(err)
	}
	stopAt := time.Now().Truncate(time.Millisecond)
	err := s.StopPromotion(ctx, row.ID, 1, stopAt)
	if !errors.Is(err, store.ErrPromotionRecoveryBlocked) {
		t.Fatalf("corrupt stock stop err=%v", err)
	}
	if got := goodsStock(t, s, 9608); got != 13 {
		t.Fatalf("blocked stop mutated stock=%d", got)
	}
	var returns int64
	s.DB().Table("mall_inventory_returns").Count(&returns)
	if returns != 0 {
		t.Fatalf("blocked stop wrote returns=%d", returns)
	}
	var allocAfter store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&allocAfter).Error; err != nil {
		t.Fatal(err)
	}
	if allocAfter.Reserved != allocBefore.Reserved || allocAfter.Sold != allocBefore.Sold || allocAfter.Returned != allocBefore.Returned || allocAfter.Version != allocBefore.Version {
		t.Fatalf("blocked stop mutated allocation: before=%+v after=%+v", allocBefore, allocAfter)
	}
	// The durable state is recovery_blocked (4) with stop_at/effective fixed to the
	// earliest D, so an operator reading SQL sees closed-but-untrusted.
	activity, _ := s.GetActivity(ctx, row.ID)
	if activity.PromotionState != 4 || activity.Status != 3 {
		t.Fatalf("blocked stop did not persist state4: %+v", activity)
	}
	wantD := minDeadline(before.EndAt.UnixMilli(), stopAt.UnixMilli())
	if activity.StopAtMs != wantD || activity.EffectiveDeadlineMs != wantD || activity.PromotionVersion != 2 {
		t.Fatalf("blocked stop D/version: stop=%d effective=%d version=%d wantD=%d", activity.StopAtMs, activity.EffectiveDeadlineMs, activity.PromotionVersion, wantD)
	}
	if got := r.HGet(ctx, seckill.MetaKey(row.ID), "status").Val(); got != "3" {
		t.Fatalf("blocked stop gate not closed: %q", got)
	}
	// A retry while still corrupt keeps state4 and the earliest D, never moving D
	// forward and never reactivating.
	later := stopAt.Add(10 * time.Minute)
	if err := s.StopPromotion(ctx, row.ID, 1, later); !errors.Is(err, store.ErrPromotionRecoveryBlocked) {
		t.Fatalf("retry corrupt stop err=%v", err)
	}
	again, _ := s.GetActivity(ctx, row.ID)
	if again.PromotionState != 4 || again.StopAtMs != wantD || again.PromotionVersion != 2 {
		t.Fatalf("blocked retry drifted: %+v", again)
	}
	// The goods view treats a preparing/blocked activity as not-active.
	if err := s.DB().Exec("UPDATE goods SET sale_mode=1 WHERE id=?", 9608).Error; err != nil {
		t.Fatal(err)
	}
	item, err := goodsView(t, s, 9608)
	if err != nil || item != "preparing" {
		t.Fatalf("blocked goods view=%q err=%v", item, err)
	}
}

func minDeadline(a, b int64) int64 {
	if b < a {
		return b
	}
	return a
}

func goodsView(t *testing.T, s *store.Store, goodsID uint64) (string, error) {
	t.Helper()
	var g mallsale.GoodsRow
	if err := s.DB().Where("id=?", goodsID).Take(&g).Error; err != nil {
		return "", err
	}
	var a *mallsale.Activity
	if g.ActivePromotionID != 0 {
		row := mallsale.Activity{}
		if err := s.DB().Where("id=?", g.ActivePromotionID).Take(&row).Error; err != nil {
			return "", err
		}
		a = &row
	}
	if err := mallsale.Effective(&g, a, time.Now()); err != nil {
		return "", err
	}
	return g.EffectiveMode, nil
}

func TestTask5bReturnUnitWhileLiveReturnsToPool(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9609, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	// One reserved unit, persisted as a ticket then timed out by the authority path.
	ev := seckill.OrderEvent{Voucher: "M20261130000000000003", ActivityID: row.ID, TenantID: 7003, GoodsID: 9609, PriceCent: 90, ItemType: 1, CreatedAtMs: time.Now().Add(-time.Hour).UnixMilli()}
	raw := marshalEvent(t, ev)
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	var allocation store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&allocation).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE mall_inventory_allocations SET reserved=1 WHERE id=?", allocation.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillTimeout, ev.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.DB().Transaction(func(tx *gorm.DB) error {
		return s.ReturnAllocationUnitTx(ctx, tx, allocation.ID, ev.Voucher, now)
	}); err != nil {
		t.Fatalf("unit return: %v", err)
	}
	var ret struct {
		Destination string
		Kind        int
	}
	if err := s.DB().Table("mall_inventory_returns").Where("return_key=?", ev.Voucher).Take(&ret).Error; err != nil {
		t.Fatal(err)
	}
	if ret.Destination != "activity_pool" || ret.Kind != 1 {
		t.Fatalf("live return=%+v", ret)
	}
	if err := s.DB().Where("id=?", allocation.ID).Take(&allocation).Error; err != nil {
		t.Fatal(err)
	}
	if allocation.Reserved != 0 || allocation.Returned != 0 {
		t.Fatalf("pool return changed budget: %+v", allocation)
	}
	var restocks int64
	s.DB().Table("seckill_outbox").Where("kind=? AND voucher_no=?", store.OutboxRestock, ev.Voucher).Count(&restocks)
	if restocks != 1 {
		t.Fatalf("pool return restock intent=%d", restocks)
	}
	// Duplicate identical return is a no-op, not a second ledger row or stock move.
	if err := s.DB().Transaction(func(tx *gorm.DB) error {
		return s.ReturnAllocationUnitTx(ctx, tx, allocation.ID, ev.Voucher, now)
	}); err != nil {
		t.Fatalf("duplicate return: %v", err)
	}
	var count int64
	s.DB().Table("mall_inventory_returns").Where("return_key=?", ev.Voucher).Count(&count)
	if count != 1 {
		t.Fatalf("duplicate return ledger=%d", count)
	}
	_ = raw
}

func TestTask5bReturnUnitAfterStopReturnsToOrdinaryOnce(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9610, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	ev := seckill.OrderEvent{Voucher: "M20261130000000000004", ActivityID: row.ID, TenantID: 7004, GoodsID: 9610, PriceCent: 90, ItemType: 1, CreatedAtMs: time.Now().Add(-time.Hour).UnixMilli()}
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	var allocation store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&allocation).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE mall_inventory_allocations SET reserved=1 WHERE id=?", allocation.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillTimeout, ev.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	// Stop first: the timeout unit is preserved (no return yet), so unused = 6.
	if err := s.StopPromotion(ctx, row.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	before := goodsStock(t, s, 9610)
	if err := s.DB().Transaction(func(tx *gorm.DB) error {
		return s.ReturnAllocationUnitTx(ctx, tx, allocation.ID, ev.Voucher, time.Now())
	}); err != nil {
		t.Fatalf("post-stop unit return: %v", err)
	}
	if got := goodsStock(t, s, 9610); got != before+1 {
		t.Fatalf("post-stop return stock=%d want%d", got, before+1)
	}
	var ret struct {
		Destination string
	}
	if err := s.DB().Table("mall_inventory_returns").Where("return_key=?", ev.Voucher).Take(&ret).Error; err != nil {
		t.Fatal(err)
	}
	if ret.Destination != "ordinary_goods" {
		t.Fatalf("post-stop destination=%q", ret.Destination)
	}
	// The restock intent for this unit is suppressed because the budget was already
	// terminally returned.
	decision, err := s.ManagedRestockDecision(ctx, row.ID, ev.Voucher, time.Now())
	if err != nil || !decision.Managed || !decision.Suppress {
		t.Fatalf("restock decision=%+v err=%v", decision, err)
	}
}

func TestTask5bReturnRejectsUnauthorizedPayload(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9611, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	var allocation store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&allocation).Error; err != nil {
		t.Fatal(err)
	}
	// A paid ticket is never timeout-authorized.
	ev := seckill.OrderEvent{Voucher: "M20261130000000000005", ActivityID: row.ID, TenantID: 7005, GoodsID: 9611, PriceCent: 90, ItemType: 1, CreatedAtMs: time.Now().Add(-time.Hour).UnixMilli()}
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillPaid, ev.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Transaction(func(tx *gorm.DB) error {
		return s.ReturnAllocationUnitTx(ctx, tx, allocation.ID, ev.Voucher, time.Now())
	}); !errors.Is(err, store.ErrPromotionState) {
		t.Fatalf("paid return err=%v", err)
	}
	// A missing create intent is refused too.
	orphan := ev
	orphan.Voucher = "M20261130000000000006"
	if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES (?,?,?,?)", orphan.Voucher, row.ID, 7006, store.SeckillTimeout).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Transaction(func(tx *gorm.DB) error {
		return s.ReturnAllocationUnitTx(ctx, tx, allocation.ID, orphan.Voucher, time.Now())
	}); !errors.Is(err, store.ErrPromotionState) {
		t.Fatalf("orphan return err=%v", err)
	}
}

func TestTask5bDoubleStopOneWinner(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9612, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- s.StopPromotion(ctx, row.ID, 1, time.Now())
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	var count int64
	s.DB().Table("mall_inventory_returns").Where("kind=2").Count(&count)
	if count != 1 {
		t.Fatalf("concurrent stop ledger=%d", count)
	}
	if got := goodsStock(t, s, 9612); got != 20 {
		t.Fatalf("concurrent stop stock=%d", got)
	}
	var success int
	for err := range results {
		if err == nil {
			success++
		}
	}
	if success != 2 {
		// One may observe the committed stop and replay idempotently; both must be
		// safe. A non-nil version conflict is also acceptable exactly once.
		if success < 1 {
			t.Fatalf("concurrent stop successes=%d", success)
		}
	}
}

func TestTask5bRelayPublishesOnlyOwnPromotionIntent(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9613, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	// Insert a foreign ordinary message with a lower id that must never be claimed.
	if err := s.DB().Exec(`INSERT INTO mall_message_outbox (event_id,topic,event_type,schema_version,aggregate_id,aggregate_version,occurred_at_ms,payload_raw,payload,deliver_at,next_run_at,status,created_at,updated_at) VALUES ('foreign-low','mall_order_work_v1','order.fulfillment',1,'1',1,1,'{}','{}',0,1,1,1,1)`).Error; err != nil {
		t.Fatal(err)
	}
	pub := &recordingPublisher{}
	now := time.Now()
	if err := s.RelayPromotionIntents(ctx, pub, now, 1); err != nil {
		t.Fatalf("relay: %v", err)
	}
	if len(pub.published) != 1 {
		t.Fatalf("published=%d", len(pub.published))
	}
	got := pub.published[0]
	if got.topic != seckill.PromotionTopic || got.env.EventType != seckill.PromotionPrepareEventType || got.env.AggregateID != fmt.Sprint(row.ID) || got.env.AggregateVersion != 1 {
		t.Fatalf("published=%+v", got)
	}
	// The foreign row remains untouched.
	var status int8
	if err := s.DB().Table("mall_message_outbox").Select("status").Where("event_id='foreign-low'").Scan(&status).Error; err != nil || status != 1 {
		t.Fatalf("foreign row status=%d err=%v", status, err)
	}
	// The promotion intent is delivered (status 2) and not republished.
	if err := s.RelayPromotionIntents(ctx, pub, now.Add(time.Minute), 10); err != nil {
		t.Fatalf("relay 2: %v", err)
	}
	if len(pub.published) != 1 {
		t.Fatalf("republished delivered intent: %d", len(pub.published))
	}
}

func TestRelayPublishesCampaignEndCommand(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9615, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Table("mall_message_outbox").
		Where("event_type=?", seckill.PromotionPrepareEventType).
		Update("status", 2).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	if err := s.StopPromotion(ctx, row.ID, 1, now); err != nil {
		t.Fatal(err)
	}
	pub := &recordingPublisher{}
	if err := s.RelayPromotionIntents(ctx, pub, now, 10); err != nil {
		t.Fatal(err)
	}
	if len(pub.published) != 1 {
		t.Fatalf("published=%d", len(pub.published))
	}
	got := pub.published[0]
	var payload store.CampaignEndPayload
	if err := json.Unmarshal(got.env.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	var allocationID uint64
	if err := s.DB().Table("seckill_activities").Where("id=?", row.ID).Pluck("allocation_id", &allocationID).Error; err != nil {
		t.Fatal(err)
	}
	if got.topic != seckill.RocketMQTopic ||
		got.env.EventType != seckill.CampaignEndRequestedType ||
		got.env.EventID != fmt.Sprintf("%s:%d:2", seckill.CampaignEndRequestedType, row.ID) ||
		got.env.SchemaVersion != 2 ||
		got.env.AggregateID != fmt.Sprint(row.ID) ||
		got.env.AggregateVersion != 2 ||
		payload.ActivityID != row.ID ||
		payload.AllocationID != allocationID ||
		payload.PromotionVersion != 2 {
		t.Fatalf("published=%+v payload=%+v", got, payload)
	}
}

func TestCampaignEndPublishFailureStaysRetryable(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9617, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Table("mall_message_outbox").
		Where("event_type=?", seckill.PromotionPrepareEventType).
		Update("status", 2).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	if err := s.StopPromotion(ctx, row.ID, 1, now); err != nil {
		t.Fatal(err)
	}
	failing := &recordingPublisher{err: errors.New("broker unavailable")}
	if err := s.RelayPromotionIntents(ctx, failing, now, 10); err == nil {
		t.Fatal("campaign-end publish failure hidden")
	}
	var pending struct {
		Status       int8
		AttemptCount uint64
	}
	if err := s.DB().Table("mall_message_outbox").
		Select("status,attempt_count").
		Where("event_type=?", seckill.CampaignEndRequestedType).
		Take(&pending).Error; err != nil {
		t.Fatal(err)
	}
	if pending.Status != 1 || pending.AttemptCount != 1 {
		t.Fatalf("pending=%+v", pending)
	}
	recovered := &recordingPublisher{}
	if err := s.RelayPromotionIntents(ctx, recovered, now.Add(2*time.Second), 10); err != nil {
		t.Fatal(err)
	}
	if len(recovered.published) != 1 || recovered.published[0].env.EventType != seckill.CampaignEndRequestedType {
		t.Fatalf("recovered=%+v", recovered.published)
	}
}

func TestTask5bHandlePromotionPrepareRejectsMismatchedEnvelope(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9614, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	var raw []byte
	if err := s.DB().Table("mall_message_outbox").Select("payload_raw").Where("aggregate_id=? AND event_type=?", fmt.Sprint(row.ID), seckill.PromotionPrepareEventType).Row().Scan(&raw); err != nil {
		t.Fatal(err)
	}
	env := promotionEnvelope(row.ID, 1, raw)
	// A tampered payload must not match the frozen intent.
	tampered := promotionEnvelope(row.ID, 1, append([]byte(nil), raw...))
	tampered.Payload = []byte(`{"schema_version":1}`)
	if err := s.HandlePromotionPrepare(ctx, tampered); !errors.Is(err, store.ErrPromotionEnvelope) {
		t.Fatalf("tampered err=%v", err)
	}
	// The exact envelope prepares and activates.
	if err := s.HandlePromotionPrepare(ctx, env); err != nil {
		t.Fatalf("exact prepare: %v", err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	if activity.PromotionState != 2 || activity.Status != 2 {
		t.Fatalf("prepared activity=%+v", activity)
	}
	// A replay is idempotent.
	if err := s.HandlePromotionPrepare(ctx, env); err != nil {
		t.Fatalf("replay: %v", err)
	}
}

func TestTask5bNaturalStopKeepsDeadlineAtEnd(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9615, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	// A late stop (after the natural end) fixes D=end, never the worker's clock.
	if err := s.StopPromotion(ctx, row.ID, 1, time.UnixMilli(end+time.Hour.Milliseconds())); err != nil {
		t.Fatalf("natural stop: %v", err)
	}
	stopped, _ := s.GetActivity(ctx, row.ID)
	if stopped.StopAtMs != end || stopped.EffectiveDeadlineMs != end {
		t.Fatalf("natural stop deadline moved: stop=%d effective=%d end=%d", stopped.StopAtMs, stopped.EffectiveDeadlineMs, end)
	}
	if got := r.HGet(ctx, seckill.MetaKey(row.ID), "stop_at_ms").Val(); got != fmt.Sprint(end) {
		t.Fatalf("redis stop deadline=%q", got)
	}
	// A retry with a later clock does not move D forward.
	if err := s.StopPromotion(ctx, row.ID, 1, time.UnixMilli(end+2*time.Hour.Milliseconds())); err != nil {
		t.Fatalf("natural stop retry: %v", err)
	}
	retried, _ := s.GetActivity(ctx, row.ID)
	if retried.StopAtMs != end {
		t.Fatalf("retry moved D to %d", retried.StopAtMs)
	}
}

func TestTask5bCensusPagesBeyondOneHundred(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9616, 1, 0, 300, 250)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	var allocation store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&allocation).Error; err != nil {
		t.Fatal(err)
	}
	// Seed 120 paid tickets and 120 returns (each spans more than one census page) plus an unrelated
	// activity's pending restock intent that must never be pulled DB-wide.
	base := time.Now().Add(-2 * time.Hour)
	for i := 0; i < 120; i++ {
		v := fmt.Sprintf("M2026113000%07d", i)
		if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status,created_at) VALUES (?,?,?,?,?)", v, row.ID, 50000+i, store.SeckillPaid, base).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 120; i++ {
		v := fmt.Sprintf("M2026113000%07d", i)
		if err := s.DB().Exec("INSERT INTO mall_inventory_returns (allocation_id,return_key,kind,quantity,destination,version,created_at_ms) VALUES (?,?,1,1,'unlimited',1,1)", allocation.ID, v).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES ('M20261130009999999999',999999,1,5)").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES ('M20261130009999999999',2,?,1)", fmt.Sprintf(`{"activity_id":%d}`, 999999)).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE mall_inventory_allocations SET sold=120,returned=120,reserved=0,version=version+1 WHERE id=?", allocation.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_activities SET sold_stock=120 WHERE id=?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.Set(ctx, seckill.StockKey(row.ID), 10, 0).Err(); err != nil {
		t.Fatal(err)
	}
	var captured []string
	if err := s.DB().Callback().Query().After("gorm:query").Register("fix1:capture", func(tx *gorm.DB) {
		sql := tx.Statement.SQL.String()
		if strings.Contains(sql, "seckill_orders") || strings.Contains(sql, "mall_inventory_returns") || strings.Contains(sql, "seckill_outbox") {
			captured = append(captured, sql)
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer s.DB().Callback().Query().Remove("fix1:capture")
	result, err := s.CensusManaged(ctx, row.ID, time.Now())
	if err != nil || !result.Trusted {
		t.Fatalf("census trusted=%v err=%v detail=%s", result.Trusted, err, result.Detail)
	}
	if result.Census.Sold != 120 || result.Census.Returned != 120 || result.Census.ClosedAwaiting != 0 {
		t.Fatalf("census=%+v", result.Census)
	}
	var ticketLimited, returnLimited, joined bool
	for _, q := range captured {
		if strings.Contains(q, "FROM `seckill_orders`") && strings.Contains(q, "LIMIT") {
			ticketLimited = true
		}
		if strings.Contains(q, "FROM `mall_inventory_returns`") && strings.Contains(q, "LIMIT") {
			returnLimited = true
		}
		if strings.Contains(q, "seckill_outbox") && strings.Contains(q, "JOIN") && strings.Contains(q, "activity_id") {
			joined = true
		}
	}
	limited := ticketLimited && returnLimited
	if !limited || !joined {
		t.Fatalf("census not bounded/filtered: limited=%v joined=%v queries=%v", limited, joined, captured)
	}
	// A malformed in-activity restock intent blocks the census rather than skipping.
	if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES ('M20261130008888888888',?,1,5)", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES ('M20261130008888888888',2,'{}',1)").Error; err != nil {
		t.Fatal(err)
	}
	blocked, err := s.CensusManaged(ctx, row.ID, time.Now())
	if err != nil || blocked.Trusted || !strings.Contains(blocked.Detail, "cannot be attributed") {
		t.Fatalf("malformed in-activity intent not blocking: %+v err=%v", blocked, err)
	}
}

func TestTask5bOperatorCensusIsReadOnly(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9617, 1, 0, 20, 7)
	s.SetPromotionRedis(r)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	var allocation store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&allocation).Error; err != nil {
		t.Fatal(err)
	}
	// A live SQL ticket makes derived reserved disagree with the stored counter.
	if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES ('M20261130007777777777',?,1,2)", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	before := allocation
	if _, err := s.CensusManaged(ctx, row.ID, time.Now()); err != nil {
		t.Fatalf("census: %v", err)
	}
	var after store.AllocationRow
	if err := s.DB().Where("id=?", allocation.ID).Take(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after.Reserved != before.Reserved || after.Sold != before.Sold || after.Returned != before.Returned || after.Version != before.Version {
		t.Fatalf("operator census wrote allocation: before=%+v after=%+v", before, after)
	}
}

func loadPrepareForTest(s *store.Store, activityID uint64) (seckill.ManagedPrepare, error) {
	var raw []byte
	if err := s.DB().Table("mall_message_outbox").Select("payload_raw").Where("aggregate_id=? AND event_type=?", fmt.Sprint(activityID), seckill.PromotionPrepareEventType).Row().Scan(&raw); err != nil {
		return seckill.ManagedPrepare{}, err
	}
	var p struct {
		ActivityID          uint64 `json:"activity_id"`
		GoodsID             uint64 `json:"goods_id"`
		AllocationID        uint64 `json:"allocation_id"`
		AllocationSource    string `json:"allocation_source"`
		Quantity            int32  `json:"quantity"`
		OrdinaryPriceCent   int64  `json:"ordinary_price_cent"`
		SeckillPriceCent    int64  `json:"seckill_price_cent"`
		StartAtMs           int64  `json:"start_at_ms"`
		EndAtMs             int64  `json:"end_at_ms"`
		EffectiveDeadlineMs int64  `json:"effective_deadline_ms"`
		PromotionVersion    uint64 `json:"promotion_version"`
		ItemType            int8   `json:"item_type"`
		FaceCent            int64  `json:"face_cent"`
		BonusCent           int64  `json:"bonus_cent"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return seckill.ManagedPrepare{}, err
	}
	return seckill.ManagedPrepare{ActivityID: p.ActivityID, GoodsID: p.GoodsID, PriceCent: p.SeckillPriceCent, FaceCent: p.FaceCent, BonusCent: p.BonusCent, ItemType: p.ItemType, StartAtMs: p.StartAtMs, EndAtMs: p.EndAtMs, AllocationID: p.AllocationID, AllocationSource: p.AllocationSource, Total: uint64(p.Quantity), PromotionVersion: p.PromotionVersion, OrdinaryPriceCent: p.OrdinaryPriceCent, EffectiveDeadlineMs: p.EffectiveDeadlineMs}, nil
}

type recordingPublisher struct {
	mu        sync.Mutex
	published []struct {
		topic string
		env   mallmq.Envelope
	}
	err error
}

func (p *recordingPublisher) Publish(_ context.Context, topic string, env mallmq.Envelope, _ time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, struct {
		topic string
		env   mallmq.Envelope
	}{topic, env})
	return p.err
}
func (p *recordingPublisher) Close() error { return nil }

var _ = redis.Nil

func marshalEvent(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func promotionEnvelope(activity, version uint64, payload []byte) mallmq.Envelope {
	return mallmq.Envelope{EventID: fmt.Sprintf("promotion.prepare:%d:%d", activity, version), EventType: seckill.PromotionPrepareEventType, SchemaVersion: 1, AggregateID: fmt.Sprint(activity), AggregateVersion: version, OccurredAtMs: time.Now().UnixMilli(), Payload: payload}
}
