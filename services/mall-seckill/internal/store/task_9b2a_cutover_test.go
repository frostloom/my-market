package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// fakeBoundary is a deterministic LegacyBoundarySource for store tests. It never
// touches a broker and never resets/commits offsets.
type fakeBoundary struct {
	boundary seckill.LegacyKafkaBoundary
	err      error
	calls    int
}

func (f *fakeBoundary) Snapshot(context.Context) (seckill.LegacyKafkaBoundary, error) {
	f.calls++
	if f.err != nil {
		return seckill.LegacyKafkaBoundary{}, f.err
	}
	return f.boundary, nil
}
func (f *fakeBoundary) Topic() string { return seckill.LegacyKafkaTopic }
func (f *fakeBoundary) Group() string { return seckill.LegacyKafkaGroupDefault }

func drained(ids ...int) *fakeBoundary {
	b := seckill.LegacyKafkaBoundary{Topic: seckill.LegacyKafkaTopic, Group: seckill.LegacyKafkaGroupDefault}
	for _, id := range ids {
		b.Partitions = append(b.Partitions, seckill.LegacyPartitionBoundary{Partition: id, HighWatermark: 4, CommittedOffset: 4})
	}
	return &fakeBoundary{boundary: b}
}

func lagging(partition int, high, committed int64) *fakeBoundary {
	return &fakeBoundary{boundary: seckill.LegacyKafkaBoundary{Topic: seckill.LegacyKafkaTopic, Group: seckill.LegacyKafkaGroupDefault, Partitions: []seckill.LegacyPartitionBoundary{
		{Partition: 0, HighWatermark: 4, CommittedOffset: 4},
		{Partition: partition, HighWatermark: high, CommittedOffset: committed},
	}}}
}

// seedLegacyActivity inserts a legacy (policy0) activity with a real goods row.
func seedLegacyActivity(t *testing.T, s *store.Store, total int32) (uint64, uint64) {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,on_sale,stock,limited) VALUES (9113,1,0,'seckill test',100,1,1000,0) ON DUPLICATE KEY UPDATE type=1,on_sale=1,stock=1000,limited=0").Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	row := store.ActivityRow{GoodsID: 9113, PriceCent: 6900, TotalStock: total, SoldStock: 0, StartAt: now.Add(-time.Hour), EndAt: now.Add(time.Hour), Status: 2}
	if err := s.DB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row.ID, row.GoodsID
}

func TestTask9b2aFreezePreservesLegacyStateAndFirstDeadline(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, goodsID := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A pending reservation with its buyer mark and deducted stock.
	pending := `{"voucher":"M20261128123456000001","activity_id":` + fmt.Sprint(id) + `,"tenant_id":920001,"goods_id":9113,"price_cent":6900,"face_cent":0,"bonus_cent":0,"item_type":1,"created_ms":1795771200123}`
	if err := rdb.HSet(ctx, seckill.PendingKey(id), "M20261128123456000001", pending).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.BuyerKey(id), "920001", "M20261128123456000001").Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, seckill.StockKey(id), 3, 0).Err(); err != nil {
		t.Fatal(err)
	}
	beforeStock, _ := rdb.Get(ctx, seckill.StockKey(id)).Int()

	// Freeze at an injected server instant well before end_at; D must be that
	// post-gate authoritative instant, never a stale caller sample.
	freezeAt := time.Now().Truncate(time.Millisecond)
	s.SetManagedClock(func() time.Time { return freezeAt })
	row, err := s.FreezeLegacy(ctx, id, "task9-020a775-r4-seckill", "freeze legacy activity", freezeAt)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	if row == nil || row.ActivityID != id || row.GoodsID != goodsID || row.Phase != store.CutoverFrozenUnconfirmed || row.Confirmed != 0 || row.OrdinaryPriceCent != 0 {
		t.Fatalf("cutover row=%+v", row)
	}
	if row.OriginalPriceCent != 6900 || row.StartAtMs <= 0 || row.EndAtMs <= 0 {
		t.Fatalf("frozen prices/window=%+v", row)
	}
	if row.EffectiveDeadlineMs != freezeAt.UnixMilli() {
		t.Fatalf("D=%d want freeze instant %d", row.EffectiveDeadlineMs, freezeAt.UnixMilli())
	}
	if row.KafkaTopic != seckill.LegacyKafkaTopic || row.KafkaGroup != seckill.LegacyKafkaGroupDefault || string(row.KafkaBoundaryRaw) != "[]" {
		t.Fatalf("kafka identity/raw=%q/%q/%q", row.KafkaTopic, row.KafkaGroup, row.KafkaBoundaryRaw)
	}

	// The SQL activity is ended, the Redis gate is closed, and every preserved key
	// (stock/buyer/pending) is untouched.
	activity, err := s.GetActivity(ctx, id)
	if err != nil || activity.Status != 3 {
		t.Fatalf("activity status=%v err=%v", activity, err)
	}
	if status := rdb.HGet(ctx, seckill.MetaKey(id), "status").Val(); status != "3" {
		t.Fatalf("redis gate status=%q", status)
	}
	if after, _ := rdb.Get(ctx, seckill.StockKey(id)).Int(); after != beforeStock {
		t.Fatalf("freeze changed stock %d->%d", beforeStock, after)
	}
	if rdb.HLen(ctx, seckill.BuyerKey(id)).Val() != 1 || rdb.HLen(ctx, seckill.PendingKey(id)).Val() != 1 {
		t.Fatal("freeze deleted buyer/pending")
	}
	if rdb.Exists(ctx, seckill.ClosedKey(id)).Val() != 0 {
		t.Fatal("freeze wrote the destructive closed marker")
	}

	// A repeated freeze keeps the FIRST D and audit, and never advances it.
	later := freezeAt.Add(time.Hour)
	again, err := s.FreezeLegacy(ctx, id, "someone-else", "second attempt", later)
	if err != nil {
		t.Fatalf("repeat freeze: %v", err)
	}
	if again.EffectiveDeadlineMs != row.EffectiveDeadlineMs || again.Operator != row.Operator || again.Reason != row.Reason || again.CreatedAtMs != row.CreatedAtMs {
		t.Fatalf("repeat freeze moved audit/D: %+v vs %+v", again, row)
	}
}

func TestTask9b2aFreezeRejectsNonLegacyAndInvalidInput(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Managed policy is never frozen by the legacy tool.
	if err := s.DB().Exec("UPDATE seckill_activities SET policy_version=2, promotion_state=2, allocation_id=9, allocation_source='finite_goods' WHERE id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.FreezeLegacy(ctx, id, "op", "reason", time.Now()); err == nil {
		t.Fatal("policy2 activity frozen by legacy tool")
	}
	if err := s.DB().Exec("UPDATE seckill_activities SET policy_version=0, promotion_state=0, allocation_id=0, allocation_source='legacy_independent' WHERE id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		operator string
		reason   string
		now      time.Time
	}{
		{"empty operator", "", "reason", time.Now()},
		{"control operator", "op\n", "reason", time.Now()},
		{"empty reason", "op", "", time.Now()},
		{"zero now", "op", "reason", time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.FreezeLegacy(ctx, id, tc.operator, tc.reason, tc.now); err == nil {
				t.Fatal("invalid freeze accepted")
			}
			var count int64
			if err := s.DB().Table("mall_legacy_cutovers").Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("invalid freeze wrote %d cutover rows: %v", count, err)
			}
		})
	}
	if _, err := s.FreezeLegacy(ctx, 1<<53, "op", "reason", time.Now()); err == nil {
		t.Fatal("out-of-range activity accepted")
	}
	if _, err := s.FreezeLegacy(ctx, 999999, "op", "reason", time.Now()); err == nil {
		t.Fatal("missing activity accepted")
	}
}

func TestTask9b2aFreezeMissingMetaIsProvenNotFabricated(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	// No warmup: no meta exists. Freezing must not create keys or invent stock.
	row, err := s.FreezeLegacy(ctx, id, "op", "never warmed", time.Now())
	if err != nil {
		t.Fatalf("freeze un-warmed: %v", err)
	}
	if row.EffectiveDeadlineMs <= 0 {
		t.Fatal("missing D")
	}
	for _, key := range []string{seckill.StockKey(id), seckill.MetaKey(id), seckill.BuyerKey(id), seckill.PendingKey(id)} {
		if rdb.Exists(ctx, key).Val() != 0 {
			t.Fatalf("freeze fabricated %s", key)
		}
	}
	// Missing meta is proof of "never warmed", which can never be certified
	// drained; the report must say so rather than infer an empty, safe gate.
	report, err := s.CutoverReport(ctx, id, drained(0))
	if err != nil {
		t.Fatal(err)
	}
	if report.DrainedReady || report.RedisMetaPresent || report.RedisGateClosed || len(report.Problems) == 0 {
		t.Fatalf("never-warmed report inferred a safe gate: %+v", report)
	}
}

func TestTask9b2aWarmupAndOnlineRefuseFrozenActivity(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	// A draft legacy activity frozen before it was ever warmed.
	id, _ := seedLegacyActivity(t, s, 4)
	if err := s.DB().Exec("UPDATE seckill_activities SET status=1 WHERE id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.FreezeLegacy(ctx, id, "op", "freeze draft", time.Now()); err != nil {
		t.Fatal(err)
	}
	if created, err := s.Warmup(ctx, rdb, id, time.Now()); err == nil || created {
		t.Fatalf("warmup after freeze created=%v err=%v", created, err)
	}
	if err := s.SetActivityOnline(ctx, id, seckill.StockKey(id)); err == nil {
		t.Fatal("SetActivityOnline after freeze accepted")
	}
	// The frozen row must still be ended and the record intact.
	activity, _ := s.GetActivity(ctx, id)
	if activity.Status != 3 {
		t.Fatalf("frozen draft reopened to status %d", activity.Status)
	}
	row, err := s.GetLegacyCutover(ctx, id)
	if err != nil || row == nil || row.Phase != store.CutoverFrozenUnconfirmed {
		t.Fatalf("cutover lost: %+v %v", row, err)
	}
	// A delayed reopen CAS (old warmup retry) must also be refused.
	if err := s.End(ctx, rdb, id, time.Now()); err == nil {
		// End on an already-ended activity may be idempotent only when nothing is
		// pending; the frozen record must survive either way.
		if row2, _ := s.GetLegacyCutover(ctx, id); row2 == nil {
			t.Fatal("End destroyed the frozen cutover record")
		}
	}
}

func TestTask9b2aDelayedReopenCannotUndoFreeze(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Simulate a delayed old close that captured the pre-freeze owner, then the
	// permanent freeze, then a delayed open from that same stale owner. The stale
	// owner value only has to be well-formed; the frozen marker is checked first.
	if err := rdb.HSet(ctx, seckill.MetaKey(id), "close_owner", strings.Repeat("a", 32)).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FreezeLegacy(ctx, id, "op", "freeze", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.MetaKey(id), "close_owner", strings.Repeat("a", 32)).Err(); err != nil {
		t.Fatal(err)
	}
	// A direct open CAS with the stale owner must be refused by the frozen marker.
	if err := seckill.MarkOpen(ctx, rdb, id); err == nil {
		t.Fatal("MarkOpen undid the freeze")
	}
	if status := rdb.HGet(ctx, seckill.MetaKey(id), "status").Val(); status != "3" {
		t.Fatalf("frozen gate reopened to %q", status)
	}
	if frozen := rdb.HGet(ctx, seckill.MetaKey(id), "frozen").Val(); frozen != "1" {
		t.Fatalf("freeze marker lost: %q", frozen)
	}
	if status := rdb.HGet(ctx, seckill.MetaKey(id), "status").Val(); status != "3" {
		t.Fatalf("MarkOpen reopened frozen gate to %q", status)
	}
}

func TestTask9b2aEndRefusesToDestroyFreezeEvidence(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.PendingKey(id), "M20261128123456000002", "{}").Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FreezeLegacy(ctx, id, "op", "freeze with pending", time.Now()); err != nil {
		t.Fatal(err)
	}
	// End must refuse BEFORE closing/reopening/dropping, so the closed gate and the
	// preserved keys stay as the cutover evidence.
	if err := s.End(ctx, rdb, id, time.Now()); !errors.Is(err, store.ErrEndBlocked) {
		t.Fatalf("End on frozen activity err=%v", err)
	}
	if status := rdb.HGet(ctx, seckill.MetaKey(id), "status").Val(); status != "3" {
		t.Fatalf("End reopened the frozen gate: %q", status)
	}
	if rdb.HLen(ctx, seckill.PendingKey(id)).Val() != 1 || rdb.Exists(ctx, seckill.StockKey(id)).Val() != 1 {
		t.Fatal("End deleted frozen evidence")
	}
}

func TestTask9b2aReportIsReadOnlyAndCompletesInventory(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, goodsID := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	// One unpaid legacy ticket with a matching mall order+item, and one pending
	// create intent that is still unfinished.
	if err := s.DB().Exec("INSERT INTO seckill_orders (voucher_no,activity_id,tenant_id,status) VALUES (?,?,?,?)", "M20261128123456000010", id, 920010, store.SeckillPendingPayment).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO mall_orders (order_no,tenant_id,status,amount_cent,idem_key,kind) VALUES (?,?,?,?,?,?)", "M20261128123456000010", 920010, 1, 6900, "idem-10", 3).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO mall_order_items (order_id,order_no,line_no,type,goods_id,qty,price_snapshot_cent) SELECT id,order_no,1,1,?,1,6900 FROM mall_orders WHERE order_no=?", goodsID, "M20261128123456000010").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES (?,?,?,1)", "M20261128123456000011", store.OutboxCreateOrder, fmt.Sprintf(`{"activity_id":%d,"tenant_id":920011,"voucher":"M20261128123456000011"}`, id)).Error; err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var out string
		if err := s.DB().Raw("SELECT CONCAT((SELECT COUNT(*) FROM mall_legacy_cutovers),'|',(SELECT COUNT(*) FROM seckill_activities WHERE id=?),'|',(SELECT status FROM seckill_activities WHERE id=?),'|',(SELECT COUNT(*) FROM seckill_orders))", id, id).Scan(&out).Error; err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := snapshot()
	report, err := s.CutoverReport(ctx, id, drained(0, 1))
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if snapshot() != before {
		t.Fatal("read-only report mutated SQL")
	}
	if report.ActivityID != id || report.GoodsID != goodsID || report.PolicyVersion != 0 || report.AllocationSource != "legacy_independent" {
		t.Fatalf("report identity=%+v", report)
	}
	if report.OriginalPriceCent != 6900 || report.OrdinaryPriceCandidateCent != 100 {
		t.Fatalf("report prices orig=%d candidate=%d (candidate must be goods.price_cent)", report.OriginalPriceCent, report.OrdinaryPriceCandidateCent)
	}
	if report.PendingCount != 0 || report.UnpaidLegacyTickets != 1 || report.MissingOrderItems != 0 {
		t.Fatalf("report counts pending=%d unpaid=%d missing=%d", report.PendingCount, report.UnpaidLegacyTickets, report.MissingOrderItems)
	}
	if report.OutboxPending != 1 || report.OutboxFailed != 0 {
		t.Fatalf("report outbox pending=%d failed=%d", report.OutboxPending, report.OutboxFailed)
	}
	if report.Cutover != nil {
		t.Fatal("report invented a cutover row")
	}
	if report.Kafka == nil || !report.Kafka.Drained() {
		t.Fatalf("report kafka=%+v", report.Kafka)
	}
	if report.DrainedReady {
		t.Fatal("drain-ready claimed with an unfinished outbox row")
	}
	if len(report.Problems) == 0 {
		t.Fatal("blocked report has no visible problem list")
	}
}

func TestTask9b2aReportFailsClosedOnKafkaAndRedisErrors(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A Kafka read error must be visible, not treated as drained.
	report, err := s.CutoverReport(ctx, id, &fakeBoundary{err: errors.New("broker down")})
	if err != nil {
		t.Fatalf("report error must be in the report: %v", err)
	}
	if report.KafkaError == "" || report.DrainedReady || report.Kafka != nil {
		t.Fatalf("kafka error not surfaced: %+v", report)
	}
	// A lagging partition blocks drain-ready but stays reportable.
	report, err = s.CutoverReport(ctx, id, lagging(1, 5, 4))
	if err != nil {
		t.Fatal(err)
	}
	if report.Kafka == nil || report.Kafka.Drained() || report.DrainedReady {
		t.Fatalf("lagging partition reported ready: %+v", report.Kafka)
	}
	// A malformed meta (wrong type) is reported, not coerced to "closed".
	if err := rdb.Set(ctx, seckill.MetaKey(id), "not-a-hash", 0).Err(); err != nil {
		t.Fatal(err)
	}
	report, err = s.CutoverReport(ctx, id, drained(0))
	if err != nil {
		t.Fatalf("malformed meta must be a report problem: %v", err)
	}
	if report.DrainedReady || len(report.Problems) == 0 {
		t.Fatalf("malformed meta treated as safe: %+v", report)
	}
}

func TestTask9b2aConfirmDrainRequiresZeroPendingAndStoresExactProof(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	row, err := s.FreezeLegacy(ctx, id, "op", "freeze", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// A pending reservation blocks the proof.
	if err := rdb.HSet(ctx, seckill.PendingKey(id), "M20261128123456000020", "{}").Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmLegacyDrain(ctx, row.ID, drained(0, 1)); err == nil {
		t.Fatal("drain confirmed with a pending reservation")
	}
	if err := rdb.HDel(ctx, seckill.PendingKey(id), "M20261128123456000020").Err(); err != nil {
		t.Fatal(err)
	}
	// An unfinished outbox row blocks it too.
	if err := s.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES (?,?,?,3)", "M20261128123456000021", store.OutboxRestock, fmt.Sprintf(`{"activity_id":%d,"tenant_id":920021,"voucher":"M20261128123456000021"}`, id)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmLegacyDrain(ctx, row.ID, drained(0, 1)); err == nil {
		t.Fatal("drain confirmed with a failed outbox row")
	}
	if err := s.DB().Exec("DELETE FROM seckill_outbox WHERE voucher_no=?", "M20261128123456000021").Error; err != nil {
		t.Fatal(err)
	}
	// A lagging partition is not a proof.
	if _, err := s.ConfirmLegacyDrain(ctx, row.ID, lagging(1, 6, 5)); err == nil {
		t.Fatal("drain confirmed with a lagging partition")
	}
	// A broker read error is not a proof.
	if _, err := s.ConfirmLegacyDrain(ctx, row.ID, &fakeBoundary{err: errors.New("broker down")}); err == nil {
		t.Fatal("drain confirmed after a read error")
	}
	// The real proof succeeds and stores the exact raw+JSON in one row.
	confirmed, err := s.ConfirmLegacyDrain(ctx, row.ID, drained(0, 1))
	if err != nil {
		t.Fatalf("confirm drain: %v", err)
	}
	const wantRaw = `[{"partition":0,"high_watermark":4,"committed_offset":4},{"partition":1,"high_watermark":4,"committed_offset":4}]`
	if string(confirmed.KafkaBoundaryRaw) != wantRaw {
		t.Fatalf("raw=%s", confirmed.KafkaBoundaryRaw)
	}
	if len(confirmed.KafkaBoundaryJSON) == 0 {
		t.Fatal("missing JSON projection")
	}
	decoded, err := seckill.DecodeLegacyBoundary(confirmed.KafkaBoundaryJSON)
	if err != nil || !decoded.Drained() || len(decoded.Partitions) != 2 {
		t.Fatalf("json projection=%s err=%v", confirmed.KafkaBoundaryJSON, err)
	}
	if confirmed.Phase != store.CutoverFrozenUnconfirmed || confirmed.OrdinaryPriceCent != 0 || confirmed.Confirmed != 0 {
		t.Fatalf("drain changed phase/price: %+v", confirmed)
	}
	// A repeated identical proof is stable: same raw, same timestamps.
	replay, err := s.ConfirmLegacyDrain(ctx, row.ID, drained(0, 1))
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if string(replay.KafkaBoundaryRaw) != wantRaw || replay.UpdatedAtMs != confirmed.UpdatedAtMs {
		t.Fatalf("replay changed stored proof: %+v", replay)
	}
	// A later high-watermark advance must NOT silently overwrite the first proof;
	// it is blocked instead of claiming the new lag is drained.
	advanced := &fakeBoundary{boundary: seckill.LegacyKafkaBoundary{Topic: seckill.LegacyKafkaTopic, Group: seckill.LegacyKafkaGroupDefault, Partitions: []seckill.LegacyPartitionBoundary{
		{Partition: 0, HighWatermark: 9, CommittedOffset: 9}, {Partition: 1, HighWatermark: 4, CommittedOffset: 4},
	}}}
	if _, err := s.ConfirmLegacyDrain(ctx, row.ID, advanced); err == nil {
		t.Fatal("later proof silently overwrote the first boundary")
	}
	stored, err := s.GetLegacyCutoverByID(ctx, row.ID)
	if err != nil || string(stored.KafkaBoundaryRaw) != wantRaw {
		t.Fatalf("first proof overwritten: %+v %v", stored, err)
	}
}

func TestTask9b2aNeverWarmedFreezeCannotBeCertifiedDrained(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	// Never warmed: no meta/gate evidence exists.
	row, err := s.FreezeLegacy(ctx, id, "op", "never warmed", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	report, err := s.CutoverReport(ctx, id, drained(0))
	if err != nil {
		t.Fatal(err)
	}
	if report.DrainedReady || len(report.Problems) == 0 {
		t.Fatalf("never-warmed activity claimed drain-ready: %+v", report)
	}
	if _, err := s.ConfirmLegacyDrain(ctx, row.ID, drained(0)); err == nil {
		t.Fatal("never-warmed activity certified drained without gate evidence")
	}
	if stored, err := s.GetLegacyCutoverByID(ctx, row.ID); err != nil || string(stored.KafkaBoundaryRaw) != "[]" {
		t.Fatalf("failed drain mutated the record: %+v %v", stored, err)
	}
}

func TestTask9b2aConfirmDrainRejectsInvalidInput(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	if _, err := s.ConfirmLegacyDrain(ctx, 0, drained(0)); err == nil {
		t.Fatal("zero cutover id accepted")
	}
	if _, err := s.ConfirmLegacyDrain(ctx, 1<<53, drained(0)); err == nil {
		t.Fatal("out-of-range cutover id accepted")
	}
	if _, err := s.ConfirmLegacyDrain(ctx, 987654, drained(0)); err == nil {
		t.Fatal("missing cutover accepted")
	}
}

func TestTask9b2aFreezeBeforePersistAllowsInflightOriginalOnly(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	ev := seckill.OrderEvent{Voucher: "M20261128123456000030", ActivityID: id, TenantID: 920030, GoodsID: 9113, PriceCent: 6900, ItemType: 1, CreatedAtMs: time.Now().Add(-time.Minute).UnixMilli()}
	payload, err := jsonMarshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.PendingKey(id), ev.Voucher, string(payload)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.BuyerKey(id), "920030", ev.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FreezeLegacy(ctx, id, "op", "freeze", time.Now()); err != nil {
		t.Fatal(err)
	}
	// A freeze-time-accepted event with the exact original pending/buyer evidence
	// persists exactly once, even though the activity is now status 3.
	result, err := s.PersistOrder(ctx, ev)
	if err != nil || result != store.Persisted {
		t.Fatalf("inflight legacy persist result=%v err=%v", result, err)
	}
	var tickets, intents int64
	if err := s.DB().Table("seckill_orders").Where("voucher_no=?", ev.Voucher).Count(&tickets).Error; err != nil || tickets != 1 {
		t.Fatalf("tickets=%d err=%v", tickets, err)
	}
	if err := s.DB().Table("seckill_outbox").Where("voucher_no=? AND kind=?", ev.Voucher, store.OutboxCreateOrder).Count(&intents).Error; err != nil || intents != 1 {
		t.Fatalf("intents=%d err=%v", intents, err)
	}
	// An exact replay is already persisted, no new ticket/intent.
	result, err = s.PersistOrder(ctx, ev)
	if err != nil || result != store.AlreadyPersisted {
		t.Fatalf("replay result=%v err=%v", result, err)
	}
	if err := s.DB().Table("seckill_orders").Where("voucher_no=?", ev.Voucher).Count(&tickets).Error; err != nil || tickets != 1 {
		t.Fatalf("replay created tickets=%d err=%v", tickets, err)
	}
}

func TestTask9b2aFreezeRejectsNewLegacyEventsAfterFreeze(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FreezeLegacy(ctx, id, "op", "freeze", time.Now()); err != nil {
		t.Fatal(err)
	}
	t.Run("no_pending_evidence", func(t *testing.T) {
		event := seckill.OrderEvent{Voucher: "M20261128123456000040", ActivityID: id, TenantID: 920040, GoodsID: 9113, PriceCent: 6900, ItemType: 1, CreatedAtMs: time.Now().Add(-time.Minute).UnixMilli()}
		if _, err := s.PersistOrder(ctx, event); err == nil {
			t.Fatal("post-freeze event without original pending accepted")
		}
		var tickets int64
		if err := s.DB().Table("seckill_orders").Where("voucher_no=?", event.Voucher).Count(&tickets).Error; err != nil || tickets != 0 {
			t.Fatalf("post-freeze created tickets=%d err=%v", tickets, err)
		}
		var intents int64
		if err := s.DB().Table("seckill_outbox").Where("voucher_no=?", event.Voucher).Count(&intents).Error; err != nil || intents != 0 {
			t.Fatalf("post-freeze created intents=%d err=%v", intents, err)
		}
	})
	// A wrong buyer mark is also refused, with no ticket/outbox/counter write.
	ev := seckill.OrderEvent{Voucher: "M20261128123456000041", ActivityID: id, TenantID: 920041, GoodsID: 9113, PriceCent: 6900, ItemType: 1, CreatedAtMs: time.Now().Add(-time.Minute).UnixMilli()}
	payload, _ := jsonMarshal(ev)
	if err := rdb.HSet(ctx, seckill.PendingKey(id), ev.Voucher, string(payload)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.BuyerKey(id), "920041", "M20261128123456999999").Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PersistOrder(ctx, ev); err == nil {
		t.Fatal("post-freeze event with wrong buyer accepted")
	}
	var sold int64
	if err := s.DB().Table("seckill_activities").Where("id=?", id).Pluck("sold_stock", &sold).Error; err != nil || sold != 0 {
		t.Fatalf("post-freeze changed sold_stock=%d err=%v", sold, err)
	}
}

func TestTask9b2aFreezeSameMillisecondInclusiveBoundary(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	freezeAt := time.Now().Truncate(time.Millisecond)
	s.SetManagedClock(func() time.Time { return freezeAt })
	row, err := s.FreezeLegacy(ctx, id, "op", "freeze", freezeAt)
	if err != nil {
		t.Fatal(err)
	}
	d := row.EffectiveDeadlineMs
	// A legacy reservation created exactly at D was accepted by the old inclusive
	// buy.lua window (now <= end_at) and must still persist with its evidence.
	atD := seckill.OrderEvent{Voucher: "M20261128123456000050", ActivityID: id, TenantID: 920050, GoodsID: 9113, PriceCent: 6900, ItemType: 1, CreatedAtMs: d}
	payload, _ := jsonMarshal(atD)
	if err := rdb.HSet(ctx, seckill.PendingKey(id), atD.Voucher, string(payload)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.BuyerKey(id), "920050", atD.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	if result, err := s.PersistOrder(ctx, atD); err != nil || result != store.Persisted {
		t.Fatalf("same-ms legacy event result=%v err=%v", result, err)
	}
	// A strictly later legacy event is refused.
	afterD := seckill.OrderEvent{Voucher: "M20261128123456000051", ActivityID: id, TenantID: 920051, GoodsID: 9113, PriceCent: 6900, ItemType: 1, CreatedAtMs: d + 1}
	payload, _ = jsonMarshal(afterD)
	if err := rdb.HSet(ctx, seckill.PendingKey(id), afterD.Voucher, string(payload)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, seckill.BuyerKey(id), "920051", afterD.Voucher).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PersistOrder(ctx, afterD); err == nil {
		t.Fatal("event after frozen D accepted")
	}
}

// TestTask9b2aReopenBeforeFreezeStillWorks proves the new frozen guard does not
// break the ordinary (non-cutover) aborted-End reopen path.
func TestTask9b2aReopenBeforeFreezeStillWorks(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, _ := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := seckill.MarkClosing(ctx, rdb, id); err != nil {
		t.Fatal(err)
	}
	if err := seckill.MarkOpen(ctx, rdb, id); err != nil {
		t.Fatalf("ordinary reopen after close refused: %v", err)
	}
	if status := rdb.HGet(ctx, seckill.MetaKey(id), "status").Val(); status != "2" {
		t.Fatalf("ordinary reopen status=%q", status)
	}
	// A cutover row for a DIFFERENT activity must not block this one.
	other, _ := seedLegacyActivity(t, s, 2)
	if _, err := s.FreezeLegacy(ctx, other, "op", "other", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatalf("unrelated freeze blocked warmup: %v", err)
	}
}

func TestTask9b2aSchemaValidatorAcceptsFreshAndRefusesWrongShape(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	ctx := context.Background()
	if err := s.ValidateLegacyCutoverSchema(ctx); err != nil {
		t.Fatalf("fresh layout refused: %v", err)
	}
	for name, mutation := range map[string]string{
		"wrong_type":          "ALTER TABLE mall_legacy_cutovers MODIFY original_price_cent INT NOT NULL",
		"wrong_default":       "ALTER TABLE mall_legacy_cutovers ALTER COLUMN phase SET DEFAULT 2",
		"non_unique_activity": "ALTER TABLE mall_legacy_cutovers DROP INDEX uk_activity, ADD KEY uk_activity (activity_id)",
		"missing_column":      "ALTER TABLE mall_legacy_cutovers DROP COLUMN kafka_group",
		"ascii_topic":         "ALTER TABLE mall_legacy_cutovers MODIFY kafka_topic VARCHAR(127) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL",
		"missing_phase_idx":   "ALTER TABLE mall_legacy_cutovers DROP INDEX idx_phase_id",
		"wrong_engine":        "ALTER TABLE mall_legacy_cutovers ENGINE=MyISAM",
	} {
		t.Run(name, func(t *testing.T) {
			if err := s.DB().Exec(mutation).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.ValidateLegacyCutoverSchema(ctx); err == nil {
				t.Fatal("wrong shape accepted")
			}
		})
	}
}

func TestTask9b2aSchemaValidatorMissingTableFails(t *testing.T) {
	s, _, cleanup := storetest.New(t)
	defer cleanup()
	if err := s.DB().Exec("DROP TABLE mall_legacy_cutovers").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ValidateLegacyCutoverSchema(context.Background()); err == nil {
		t.Fatal("missing table accepted")
	}
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }
