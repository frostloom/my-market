package store_test

// Task9b2b seckill-store tests: explicit ordinary-price confirmation, the bounded
// normalization batch driver (with a fake order RPC), phase3 readiness over the
// WHOLE activity, and the Configure legacy-ready gate.
//
// Every fixture runs in the private storetest schema/Redis and contacts no broker,
// order RPC or live resource. The order authority is a deterministic fake.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

// fakeNormalizeClient records each call and, by default, simulates the order
// authority committing a policy3 origin+quote. It never touches SQL itself; the
// test seeds the expected origin/quote rows when it wants "verified".
type fakeNormalizeClient struct {
	calls  []string
	failOn string
	reply  func(orderNo string) *mallv1.OrderReply
	// seedAfter, when set, runs after a call to write the canonical origin/quote
	// rows the store verifier expects.
	seedAfter func(t *testing.T, orderNo string)
}

func (f *fakeNormalizeClient) NormalizeLegacySeckillOrder(_ context.Context, req *mallv1.NormalizeLegacySeckillOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
	f.calls = append(f.calls, req.GetOrderNo())
	if f.failOn != "" && req.GetOrderNo() == f.failOn {
		return nil, errors.New("transient order rpc failure")
	}
	if f.reply != nil {
		return f.reply(req.GetOrderNo()), nil
	}
	return &mallv1.OrderReply{OrderNo: req.GetOrderNo(), Status: "created"}, nil
}

var _ store.NormalizeClient = (*fakeNormalizeClient)(nil)

// legacyBatchFixture seeds one frozen legacy activity with N tickets and a
// confirmed migrating cutover, returning the activity/cutover ids and vouchers.
type legacyBatchFixture struct {
	activityID uint64
	cutoverID  uint64
	goodsID    uint64
	vouchers   []string
}

// seedBatchActivity is defined in task_9b2b_store_test.go's companion using the
// storetest miniredis + DB directly.
func seedBatchActivity(t *testing.T, s *store.Store, n int, confirmed int8) legacyBatchFixture {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,orig_price_cent,stock,limited,on_sale) VALUES (9401,1,0,'task9b2b-batch',150,999,1000,0,1) ON DUPLICATE KEY UPDATE price_cent=150,on_sale=1").Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.DB().Exec("INSERT INTO seckill_activities (goods_id,seckill_price_cent,total_stock,start_at,end_at,status,policy_version,promotion_version,ordinary_price_cent,effective_deadline_ms,promotion_state,allocation_id,allocation_source) VALUES (9401,90,?,?,?,3,0,0,0,0,0,0,'legacy_independent')",
		n, now.Add(-2*time.Hour), now.Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	var activityID uint64
	if err := s.DB().Raw("SELECT id FROM seckill_activities WHERE goods_id=9401").Scan(&activityID).Error; err != nil || activityID == 0 {
		t.Fatal("activity id", err)
	}
	phase, confirmedVal, ordinary := int8(store.CutoverMigrating), confirmed, int64(150)
	if confirmed == 0 {
		phase, ordinary = store.CutoverFrozenUnconfirmed, 0
	}
	startMS, endMS := now.Add(-2*time.Hour).UnixMilli(), now.Add(-time.Hour).UnixMilli()
	if err := s.DB().Exec(`INSERT INTO mall_legacy_cutovers (activity_id,goods_id,original_price_cent,ordinary_price_cent,start_at_ms,end_at_ms,effective_deadline_ms,phase,confirmed,migration_after_order_id,operator,reason,kafka_topic,kafka_group,kafka_boundary_raw,kafka_boundary_json,created_at_ms,updated_at_ms)
		VALUES (?,9401,90,?,?,?,?,?,?,0,'op','reason','seckill.orders','seckill-persist','[{"partition":0,"high_watermark":4,"committed_offset":4}]','[{"partition":0,"high_watermark":4,"committed_offset":4}]',?,?)`,
		activityID, ordinary, startMS, endMS, endMS, phase, confirmedVal, now.UnixMilli(), now.UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	var cutoverID uint64
	if err := s.DB().Raw("SELECT id FROM mall_legacy_cutovers WHERE activity_id=?", activityID).Scan(&cutoverID).Error; err != nil || cutoverID == 0 {
		t.Fatal("cutover id", err)
	}
	f := legacyBatchFixture{activityID: activityID, cutoverID: cutoverID, goodsID: 9401}
	for i := 0; i < n; i++ {
		v := fmtVoucher(int64(i + 1))
		f.vouchers = append(f.vouchers, v)
		if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status,created_at,updated_at) VALUES (?,?,?,2,?,?)",
			v, activityID, 950000+uint64(i), now.Add(-30*time.Minute), now).Error; err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func fmtVoucher(seq int64) string {
	return "M20261201120000" + pad6(seq)
}

func pad6(n int64) string {
	s := "000000" + itoa(n)
	return s[len(s)-6:]
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// seedOrderForVoucher inserts a mall_orders row (created) and, when normalized,
// the canonical policy3 origin + quote v1 the store verifier expects.
func seedOrderForVoucher(t *testing.T, s *store.Store, f legacyBatchFixture, voucher string, normalized bool) {
	t.Helper()
	var tenant uint64
	if err := s.DB().Raw("SELECT tenant_id FROM seckill_orders WHERE voucher_no=?", voucher).Scan(&tenant).Error; err != nil {
		t.Fatal(err)
	}
	created := time.Now().Add(-40 * time.Minute)
	status := int8(1)
	curVersion := uint64(0)
	if normalized {
		curVersion = 1
	}
	if err := s.DB().Exec("INSERT INTO mall_orders (order_no,tenant_id,status,amount_cent,idem_key,kind,current_quote_version,created_at,updated_at) VALUES (?,?,?,90,?,3,?,?,?)",
		voucher, tenant, status, "seckill:"+voucher, curVersion, created, created).Error; err != nil {
		t.Fatal(err)
	}
	if !normalized {
		return
	}
	if err := s.DB().Exec(`INSERT INTO mall_order_origins (order_no,event_id,tenant_id,activity_id,allocation_id,goods_id,promotion_version,policy_version,accepted_at_ms,start_at_ms,end_at_ms,ordinary_price_cent,seckill_price_cent,face_value_cent,bonus_cent,item_type,created_at_ms)
		VALUES (?,?,?,?,0,?,?,3,?,?,?,150,90,0,0,1,?)`,
		voucher, "legacy.normalized:"+voucher, tenant, f.activityID, f.goodsID, f.cutoverID,
		created.UnixMilli(), time.Now().Add(-2*time.Hour).UnixMilli(), time.Now().Add(-time.Hour).UnixMilli(), time.Now().UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO mall_order_quotes (order_no,quote_version,price_phase,amount_cent,discount_deadline_ms,payment_deadline_ms,repriced_at_ms,created_at_ms) VALUES (?,1,'ordinary',150,?,?,?,?)",
		voucher, time.Now().Add(-time.Hour).UnixMilli(), time.Now().Add(-time.Hour).UnixMilli()+30*60*1000, time.Now().UnixMilli(), time.Now().UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------------------
// Price confirmation

func TestTask9b2bConfirmPriceRequiresDrainOwnerAndExactGoodsPrice(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, goodsID := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Freeze + drain so the price confirmation preconditions hold.
	now := time.Now().Truncate(time.Millisecond)
	s.SetManagedClock(func() time.Time { return now })
	if _, err := s.FreezeLegacy(ctx, id, store.LegacyNormalizeOwner, "freeze", now); err != nil {
		t.Fatal(err)
	}
	cutover, err := s.GetLegacyCutover(ctx, id)
	if err != nil || cutover == nil {
		t.Fatalf("cutover=%v err=%v", cutover, err)
	}
	drain := drained(0, 1)
	if _, err := s.ConfirmLegacyDrain(ctx, cutover.ID, drain); err != nil {
		t.Fatalf("confirm drain: %v", err)
	}
	// goods.price_cent is 100 (seedLegacyActivity). Wrong price is refused.
	if _, err := s.ConfirmLegacyOrdinaryPrice(ctx, id, 99, store.LegacyNormalizeOwner, "op", "r"); !errors.Is(err, store.ErrLegacyNormalizeNotReady) {
		t.Fatalf("wrong price err=%v", err)
	}
	// Wrong owner is refused before any read/write.
	if _, err := s.ConfirmLegacyOrdinaryPrice(ctx, id, 100, "someone", "op", "r"); !errors.Is(err, store.ErrLegacyNormalizeNotReady) {
		t.Fatalf("wrong owner err=%v", err)
	}
	// Exact current goods price succeeds and moves phase1 → phase2.
	confirmedRow, err := s.ConfirmLegacyOrdinaryPrice(ctx, id, 100, store.LegacyNormalizeOwner, "op", "r")
	if err != nil {
		t.Fatalf("confirm price: %v", err)
	}
	if confirmedRow.Phase != store.CutoverMigrating || confirmedRow.Confirmed != 1 || confirmedRow.OrdinaryPriceCent != 100 {
		t.Fatalf("confirmed=%+v", confirmedRow)
	}
	if confirmedRow.EffectiveDeadlineMs != cutover.EffectiveDeadlineMs {
		t.Fatal("confirmation changed the frozen D")
	}
	// A repeat with the SAME price is idempotent (still phase2).
	if _, err := s.ConfirmLegacyOrdinaryPrice(ctx, id, 100, store.LegacyNormalizeOwner, "op2", "r2"); err != nil {
		t.Fatalf("idempotent confirm: %v", err)
	}
	_ = goodsID
}

func TestTask9b2bConfirmPriceRefusesWithoutDrainProof(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	s.SetManagedClock(func() time.Time { return now })
	if _, err := s.FreezeLegacy(ctx, id, store.LegacyNormalizeOwner, "freeze", now); err != nil {
		t.Fatal(err)
	}
	// No drain confirmation yet: the price confirmation must refuse.
	if _, err := s.ConfirmLegacyOrdinaryPrice(ctx, id, 100, store.LegacyNormalizeOwner, "op", "r"); !errors.Is(err, store.ErrLegacyNormalizeNotReady) {
		t.Fatalf("no-drain price confirm err=%v", err)
	}
}

// ---------------------------------------------------------------------------
// Batch driver / cursor / phase3 readiness

func TestTask9b2bBatchNormalizesPageAndAdvancesCursor(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	f := seedBatchActivity(t, s, 3, 1)
	// Provide a warm/drained/frozen gate for phase3 readiness.
	seedFrozenGate(t, s, rdb, f.activityID)
	client := &fakeNormalizeClient{seedAfter: func(t *testing.T, orderNo string) { seedOrderForVoucher(t, s, f, orderNo, true) }}
	// Fake "seedAfter" runs after the call in the driver via a wrapper.
	wrapped := &seedingClient{inner: client, seed: client.seedAfter, t: t}
	report, err := s.NormalizeLegacyBatch(ctx, f.activityID, wrapped, 2)
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if report.Scanned != 2 || report.Normalized != 2 {
		t.Fatalf("report=%+v", report)
	}
	// Cursor persisted to the 2nd ticket's order id.
	cutover, _ := s.GetLegacyCutover(ctx, f.activityID)
	if cutover.MigrationAfterOrderID == 0 {
		t.Fatal("cursor not persisted")
	}
	// A second page normalizes the remaining ticket and reaches phase3.
	report2, err := s.NormalizeLegacyBatch(ctx, f.activityID, wrapped, 100)
	if err != nil {
		t.Fatalf("batch2: %v", err)
	}
	if report2.Normalized != 1 || !report2.Phase3Ready {
		t.Fatalf("report2=%+v", report2)
	}
	cutover2, _ := s.GetLegacyCutover(ctx, f.activityID)
	if cutover2.Phase != store.CutoverNormalizedReady {
		t.Fatalf("phase=%d", cutover2.Phase)
	}
}

func TestTask9b2bBatchBlockedOnRPCFailureDoesNotAdvanceCursor(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	f := seedBatchActivity(t, s, 2, 1)
	seedFrozenGate(t, s, rdb, f.activityID)
	client := &fakeNormalizeClient{failOn: f.vouchers[0]}
	report, err := s.NormalizeLegacyBatch(ctx, f.activityID, client, 10)
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if report.Blocked != 1 || report.Normalized != 0 {
		t.Fatalf("report=%+v", report)
	}
	cutover, _ := s.GetLegacyCutover(ctx, f.activityID)
	if cutover.MigrationAfterOrderID != 0 {
		t.Fatalf("cursor advanced past a blocked order: %d", cutover.MigrationAfterOrderID)
	}
	if cutover.Phase != store.CutoverMigrating {
		t.Fatalf("blocked batch advanced phase to %d", cutover.Phase)
	}
}

func TestTask9b2bBatchRequiresConfirmedMigratingCutover(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	f := seedBatchActivity(t, s, 1, 0) // unconfirmed phase1
	client := &fakeNormalizeClient{}
	if _, err := s.NormalizeLegacyBatch(ctx, f.activityID, client, 10); !errors.Is(err, store.ErrLegacyNormalizeNotReady) {
		t.Fatalf("unconfirmed batch err=%v", err)
	}
	if len(client.calls) != 0 {
		t.Fatal("unconfirmed batch issued an order RPC")
	}
}

// seedingClient writes the canonical origin/quote rows AFTER each fake RPC call,
// simulating the order authority committing the normalization.
type seedingClient struct {
	inner store.NormalizeClient
	seed  func(t *testing.T, orderNo string)
	t     *testing.T
}

func (c *seedingClient) NormalizeLegacySeckillOrder(ctx context.Context, req *mallv1.NormalizeLegacySeckillOrderReq, opts ...grpc.CallOption) (*mallv1.OrderReply, error) {
	reply, err := c.inner.NormalizeLegacySeckillOrder(ctx, req, opts...)
	if err == nil && c.seed != nil {
		c.seed(c.t, req.GetOrderNo())
	}
	return reply, err
}

// seedFrozenGate writes a closed+frozen Redis gate with zero pending directly in
// the private miniredis, so requireLegacyDrained passes. It does not add a cutover
// row (the fixture already did) and never contacts a live resource.
func seedFrozenGate(t *testing.T, s *store.Store, rdb *redis.Client, activityID uint64) {
	t.Helper()
	ctx := context.Background()
	if err := rdb.HSet(ctx, seckill.MetaKey(activityID), "status", "3", "frozen", "1").Err(); err != nil {
		t.Fatalf("seed frozen gate: %v", err)
	}
	_ = s
}

// ---------------------------------------------------------------------------
// Configure legacy-ready gate

func TestTask9b2bConfigureBlocksUntilLegacyCutoverPhase3(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	f := seedBatchActivity(t, s, 0, 1)
	// A fresh managed activity on the SAME goods must be refused while the legacy
	// cutover is only phase2 (migrating).
	now := time.Now().Truncate(time.Millisecond)
	if _, err := s.ConfigurePromotion(ctx, f.goodsID, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: 5, StartAt: now.Add(-time.Second), EndAt: now.Add(time.Hour)}, "merchant"); err == nil {
		t.Fatal("configure allowed with a phase2 legacy cutover")
	}
	// Ordinary purchase / another goods is unaffected: configuring a DIFFERENT
	// goods with no cutover still succeeds.
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,orig_price_cent,face_value_cent,stock,limited,on_sale) VALUES (9402,1,0,'other',100,999,0,10,1,1)").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfigurePromotion(ctx, 9402, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: 5, StartAt: now.Add(-time.Second), EndAt: now.Add(time.Hour)}, "merchant"); err != nil {
		t.Fatalf("configure other goods blocked: %v", err)
	}
	// Advance the cutover to phase3 and end the legacy activity: configure now
	// succeeds (the legacy activity is status3, no live tickets, no pending outbox).
	if err := s.DB().Exec("UPDATE mall_legacy_cutovers SET phase=? WHERE activity_id=?", store.CutoverNormalizedReady, f.activityID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE goods SET sale_mode=0,active_promotion_id=0 WHERE id=9402").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfigurePromotion(ctx, f.goodsID, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: 5, StartAt: now.Add(-time.Second), EndAt: now.Add(time.Hour)}, "merchant"); err != nil {
		t.Fatalf("configure after phase3: %v", err)
	}
}

var _ = mallsale.PolicyNormalizedLegacy
var _ = strings.TrimSpace
