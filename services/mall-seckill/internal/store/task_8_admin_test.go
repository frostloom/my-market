package store_test

// Task8 store-level admin acceptance: owned SQL + private miniredis only.
// Configure reuses the Task5a lifecycle; list exposes policy2 states that the
// public view hides; stop uses the server clock and never reopens; managed-create
// requeue is only allowed for a proven, still-claimable failed source.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

func TestTask8ListManagedPromotionsStatesAndOrdering(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	s.SetPromotionRedis(r)
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	for _, goodsID := range []uint64{9811, 9812} {
		if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,orig_price_cent,face_value_cent,bonus_cent,stock,limited,on_sale) VALUES (?,1,0,'admin list',100,999,0,0,20,0,1)", goodsID).Error; err != nil {
			t.Fatal(err)
		}
	}
	active, err := s.ConfigurePromotion(ctx, 9811, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: 5, StartAt: now.Add(-time.Minute), EndAt: now.Add(time.Hour)}, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PreparePromotion(ctx, active.ID); err != nil {
		t.Fatal(err)
	}
	preparing, err := s.ConfigurePromotion(ctx, 9812, 0, store.PromotionConfig{SeckillPriceCent: 80, Quantity: 4, StartAt: now.Add(time.Minute), EndAt: now.Add(2 * time.Hour)}, "ops")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListManagedPromotions(ctx, 0, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ActivityID != active.ID || rows[1].ActivityID != preparing.ID {
		t.Fatalf("rows=%+v", rows)
	}
	if rows[0].StateName() != "active" || rows[1].StateName() != "preparing" {
		t.Fatalf("states=%s/%s", rows[0].StateName(), rows[1].StateName())
	}
	if rows[0].SaleModeVersion == 0 || rows[0].OrdinaryPriceCent != 100 || rows[0].SeckillPriceCent != 90 || rows[0].Quantity != 5 {
		t.Fatalf("view=%+v", rows[0])
	}
	if rows[0].EffectiveDeadlineMs != rows[0].EndAtMs {
		t.Fatalf("deadline=%d end=%d", rows[0].EffectiveDeadlineMs, rows[0].EndAtMs)
	}
	// goods filter and after/limit paging stay ID ascending.
	filtered, err := s.ListManagedPromotions(ctx, 0, 100, 9812)
	if err != nil || len(filtered) != 1 || filtered[0].ActivityID != preparing.ID {
		t.Fatalf("filtered=%+v err=%v", filtered, err)
	}
	paged, err := s.ListManagedPromotions(ctx, active.ID, 1, 0)
	if err != nil || len(paged) != 1 || paged[0].ActivityID != preparing.ID {
		t.Fatalf("paged=%+v err=%v", paged, err)
	}
	for _, c := range []struct {
		after uint64
		limit int
	}{{0, 0}, {0, 101}, {mallsale.MaxExactID + 1, 1}} {
		if _, err := s.ListManagedPromotions(ctx, c.after, c.limit, 0); err == nil {
			t.Fatalf("accepted after=%d limit=%d", c.after, c.limit)
		}
	}
}

// TestTask8LostGoodsActivityStaysVisible proves a policy2 activity whose goods
// row was deleted must not disappear from the admin view: it remains listed and
// readable with sale_mode_version=0 as the recovery signal. Nothing is invented
// (no ordinary price, no pointer/stock/source rewrite) and the goods is not
// recreated.
func TestTask8LostGoodsActivityStaysVisible(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	s.SetPromotionRedis(r)
	ctx := context.Background()
	row := seedPromotion(t, s, 9861, 1, 0, 20, 5)
	// Simulate a lost goods row; the activity and its allocation remain.
	if err := s.DB().Exec("DELETE FROM goods WHERE id=?", row.GoodsID).Error; err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListManagedPromotions(ctx, 0, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found *store.ManagedPromotionView
	for i := range rows {
		if rows[i].ActivityID == row.ID {
			found = &rows[i]
		}
	}
	if found == nil {
		t.Fatalf("lost-goods activity vanished from list: %+v", rows)
	}
	if found.SaleModeVersion != 0 || found.GoodsID != row.GoodsID || found.SeckillPriceCent != row.PriceCent || found.OrdinaryPriceCent != row.OrdinaryPriceCent || found.AllocationID != row.AllocationID || found.AllocationSource != row.AllocationSource {
		t.Fatalf("lost-goods view=%+v", found)
	}
	one, err := s.GetManagedPromotion(ctx, row.ID)
	if err != nil || one == nil || one.ActivityID != row.ID || one.SaleModeVersion != 0 {
		t.Fatalf("lost-goods get=%+v err=%v", one, err)
	}
	// The source was not repaired or recreated by the read path.
	var count int64
	if err := s.DB().Table("goods").Where("id=?", row.GoodsID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("read path recreated goods: count=%d err=%v", count, err)
	}
	// Stop still fails closed when the source anchor is missing.
	if err := s.StopPromotion(ctx, row.ID, row.PromotionVersion, time.Now().Truncate(time.Millisecond)); err == nil {
		t.Fatal("stop with a missing goods anchor succeeded")
	}
}

func TestTask8StopUsesServerClockAndNeverReopens(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	s.SetPromotionRedis(r)
	ctx := context.Background()
	row := seedPromotion(t, s, 9821, 1, 0, 20, 5)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.GetActivity(ctx, row.ID)
	if err != nil || fresh == nil {
		t.Fatalf("get=%v %v", fresh, err)
	}
	stopAt := time.Now().Truncate(time.Millisecond)
	if err := s.StopPromotion(ctx, row.ID, fresh.PromotionVersion, stopAt); err != nil {
		t.Fatalf("stop: %v", err)
	}
	view, err := s.GetManagedPromotion(ctx, row.ID)
	if err != nil || view == nil {
		t.Fatalf("view=%v %v", view, err)
	}
	if view.StateName() != "stopped" || view.StopAtMs != stopAt.UnixMilli() || view.EffectiveDeadlineMs != stopAt.UnixMilli() {
		t.Fatalf("view=%+v stop=%d", view, stopAt.UnixMilli())
	}
	if view.PromotionVersion != fresh.PromotionVersion+1 {
		t.Fatalf("version=%d want=%d", view.PromotionVersion, fresh.PromotionVersion+1)
	}
	// A later stop request must not move D forward or reopen the gate.
	later := stopAt.Add(10 * time.Minute)
	if err := s.StopPromotion(ctx, row.ID, fresh.PromotionVersion, later); err != nil {
		t.Fatalf("replay stop: %v", err)
	}
	again, err := s.GetManagedPromotion(ctx, row.ID)
	if err != nil || again.StopAtMs != stopAt.UnixMilli() {
		t.Fatalf("replay moved D: %+v %v", again, err)
	}
	// A foreign (never-issued) expected version is a typed conflict.
	if err := s.StopPromotion(ctx, row.ID, fresh.PromotionVersion+9, later); err == nil {
		t.Fatal("stale stop version accepted")
	} else if code, _, ok := mallerr.FromGRPC(mallerr.ToGRPC(err)); !ok || code != mallerr.CodeIdempotencyConflict {
		t.Fatalf("stale stop code=%v err=%v", code, err)
	}
}

func TestTask8ListFailedManagedCreatesOnlyPolicy2Failed(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	f := storetest.SeedManagedIntent(t, s, r, 9831, 1, 0, 20, 5, 9901, storetest.ManagedVoucher(8301), time.Now().Truncate(time.Millisecond))
	f.AcceptManagedTicket(t, s)
	// A second, legacy create row must never surface on the managed page.
	if err := s.DB().Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,status) VALUES (?,1,?,3)", storetest.ManagedVoucher(8302), `{"voucher":"M202612011200008302"}`).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_outbox SET status=3,last_error='durable conflict' WHERE id=?", f.OutboxID).Error; err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListFailedManagedCreates(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].TaskID != f.OutboxID || rows[0].ActivityID != f.Activity.ID || rows[0].Voucher != f.Event.Voucher || rows[0].LastError != "durable conflict" {
		t.Fatalf("rows=%+v", rows)
	}
	if len(rows[0].OriginalPayload) == 0 || !json.Valid(rows[0].OriginalPayload) {
		t.Fatalf("payload=%q", rows[0].OriginalPayload)
	}
	for _, c := range []struct {
		after uint64
		limit int
	}{{0, 0}, {0, 101}} {
		if _, err := s.ListFailedManagedCreates(ctx, c.after, c.limit); err == nil {
			t.Fatalf("accepted after=%d limit=%d", c.after, c.limit)
		}
	}
}

func TestTask8RequeueManagedCreateSafeAndFenced(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	f := storetest.SeedManagedIntent(t, s, r, 9841, 1, 0, 20, 5, 9902, storetest.ManagedVoucher(8401), time.Now().Truncate(time.Millisecond))
	f.AcceptManagedTicket(t, s)
	if err := s.DB().Exec("UPDATE seckill_outbox SET status=3,last_error='durable conflict',retry_count=2 WHERE id=?", f.OutboxID).Error; err != nil {
		t.Fatal(err)
	}
	var before struct {
		Generation, DependencyAttempts uint64
		Retry                          int
		Payload                        []byte
		Voucher                        string
	}
	if err := s.DB().Raw("SELECT generation,dependency_attempts,retry_count,payload,voucher_no FROM seckill_outbox WHERE id=?", f.OutboxID).Row().Scan(&before.Generation, &before.DependencyAttempts, &before.Retry, &before.Payload, &before.Voucher); err != nil {
		t.Fatal(err)
	}
	if err := s.RequeueManagedCreate(ctx, f.OutboxID, before.Generation, "admin-ops", "known source repaired"); err != nil {
		t.Fatalf("requeue: %v", err)
	}
	var after struct {
		Status                         int8
		Generation, DependencyAttempts uint64
		Retry                          int
		LeaseOwner                     string
		LeaseUntil                     int64
		LastError                      string
		Payload                        []byte
		Voucher                        string
		NextRunAt                      time.Time
	}
	if err := s.DB().Raw("SELECT status,generation,dependency_attempts,retry_count,lease_owner,lease_until,last_error,payload,voucher_no,next_run_at FROM seckill_outbox WHERE id=?", f.OutboxID).Row().Scan(&after.Status, &after.Generation, &after.DependencyAttempts, &after.Retry, &after.LeaseOwner, &after.LeaseUntil, &after.LastError, &after.Payload, &after.Voucher, &after.NextRunAt); err != nil {
		t.Fatal(err)
	}
	if after.Status != 1 || after.Generation != before.Generation+1 || after.LeaseOwner != "" || after.LeaseUntil != 0 || after.LastError != "" {
		t.Fatalf("after=%+v", after)
	}
	if string(after.Payload) != string(before.Payload) || after.Voucher != before.Voucher || after.Retry != before.Retry || after.DependencyAttempts != before.DependencyAttempts {
		t.Fatalf("immutable source mutated: %+v", after)
	}
	if after.NextRunAt.After(time.Now().Add(5 * time.Second)) {
		t.Fatalf("next_run_at not fresh: %v", after.NextRunAt)
	}
	// The audit identity is the outbox ID, not the activity ID.
	messageID := fmt.Sprintf("%d", f.OutboxID)
	var audits int64
	if err := s.DB().Table("mall_task_audits").Where("source=? AND message_id=?", "seckill_managed_create", messageID).Count(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("audit rows after requeue=%d", audits)
	}
	var audit struct {
		From, To uint64
		Operator string
		Reason   string
	}
	if err := s.DB().Raw("SELECT from_generation,to_generation,operator,reason FROM mall_task_audits WHERE source=? AND message_id=?", "seckill_managed_create", messageID).Row().Scan(&audit.From, &audit.To, &audit.Operator, &audit.Reason); err != nil {
		t.Fatal(err)
	}
	if audit.From != before.Generation || audit.To != before.Generation+1 || audit.Operator != "admin-ops" || audit.Reason != "known source repaired" {
		t.Fatalf("audit=%+v", audit)
	}
	// A repeated request with the now-stale generation is a typed conflict and
	// appends no second audit row.
	if err := s.RequeueManagedCreate(ctx, f.OutboxID, before.Generation, "admin-ops", "repeat"); err == nil {
		t.Fatal("stale requeue accepted")
	} else if code, _, ok := mallerr.FromGRPC(mallerr.ToGRPC(err)); !ok || code != mallerr.CodeIdempotencyConflict {
		t.Fatalf("stale code=%v err=%v", code, err)
	}
	var auditCount int64
	if err := s.DB().Table("mall_task_audits").Where("source=? AND message_id=?", "seckill_managed_create", messageID).Count(&auditCount).Error; err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("audit rows=%d", auditCount)
	}
}

func TestTask8RequeueManagedCreateRefusesUnsafeSources(t *testing.T) {
	s, r, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	f := storetest.SeedManagedIntent(t, s, r, 9851, 1, 0, 20, 5, 9903, storetest.ManagedVoucher(8501), now)
	f.AcceptManagedTicket(t, s)
	markFailed := func(id uint64, gen uint64) {
		t.Helper()
		if err := s.DB().Exec("UPDATE seckill_outbox SET status=3,generation=? WHERE id=?", gen, id).Error; err != nil {
			t.Fatal(err)
		}
	}
	assertUnsafe := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: unsafe requeue accepted", name)
		}
		if code, _, ok := mallerr.FromGRPC(mallerr.ToGRPC(err)); !ok || code != mallerr.CodeFulfillmentInProgress {
			t.Fatalf("%s: code=%v err=%v", name, code, err)
		}
	}
	// Active lease is never preempted.
	markFailed(f.OutboxID, 3)
	if err := s.DB().Exec("UPDATE seckill_outbox SET lease_owner='other',lease_until=? WHERE id=?", time.Now().Add(time.Minute).UnixMilli(), f.OutboxID).Error; err != nil {
		t.Fatal(err)
	}
	assertUnsafe("lease", s.RequeueManagedCreate(ctx, f.OutboxID, 3, "ops", "lease held"))
	if err := s.DB().Exec("UPDATE seckill_outbox SET lease_owner='',lease_until=0 WHERE id=?", f.OutboxID).Error; err != nil {
		t.Fatal(err)
	}
	// Wrong generation is a typed stale conflict, not an unsafe-source verdict.
	if err := s.RequeueManagedCreate(ctx, f.OutboxID, 2, "ops", "stale generation"); err == nil {
		t.Fatal("stale generation accepted")
	} else if code, _, ok := mallerr.FromGRPC(mallerr.ToGRPC(err)); !ok || code != mallerr.CodeIdempotencyConflict {
		t.Fatalf("generation: code=%v err=%v", code, err)
	}
	// A resolved ticket is not a create source.
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillPaid, f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	assertUnsafe("resolved", s.RequeueManagedCreate(ctx, f.OutboxID, 3, "ops", "resolved ticket"))
	if err := s.DB().Exec("UPDATE seckill_orders SET status=? WHERE voucher_no=?", store.SeckillPendingPayment, f.Event.Voucher).Error; err != nil {
		t.Fatal(err)
	}
	// recovery_blocked activity stays gated.
	if err := s.DB().Exec("UPDATE seckill_activities SET promotion_state=? WHERE id=?", mallsale.StateRecoveryBlocked, f.Activity.ID).Error; err != nil {
		t.Fatal(err)
	}
	assertUnsafe("state4", s.RequeueManagedCreate(ctx, f.OutboxID, 3, "ops", "state4"))
	if err := s.DB().Exec("UPDATE seckill_activities SET promotion_state=? WHERE id=?", mallsale.StateActive, f.Activity.ID).Error; err != nil {
		t.Fatal(err)
	}
	// A malformed raw cannot be recovered by guessing.
	original := f.Event
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	// The JSON column rejects syntactically invalid text, so the reachable
	// corruption is valid JSON that cannot describe a policy2 source.
	if err := s.DB().Exec("UPDATE seckill_outbox SET payload=? WHERE id=?", `{"voucher":"M202612011200008501","policy_version":2,"extra":1}`, f.OutboxID).Error; err != nil {
		t.Fatal(err)
	}
	assertUnsafe("badraw", s.RequeueManagedCreate(ctx, f.OutboxID, 3, "ops", "bad raw"))
	if err := s.DB().Exec("UPDATE seckill_outbox SET payload=? WHERE id=?", string(raw), f.OutboxID).Error; err != nil {
		t.Fatal(err)
	}
	// An allocation from a legacy/manual source is never converted.
	if err := s.DB().Exec("UPDATE mall_inventory_allocations SET source='legacy_independent' WHERE id=?", f.Allocation.ID).Error; err != nil {
		t.Fatal(err)
	}
	assertUnsafe("manual source", s.RequeueManagedCreate(ctx, f.OutboxID, 3, "ops", "manual"))
	if err := s.DB().Exec("UPDATE mall_inventory_allocations SET source='finite_goods' WHERE id=?", f.Allocation.ID).Error; err != nil {
		t.Fatal(err)
	}
	// Bounded input is validated before any SQL work.
	for _, c := range []struct {
		name      string
		id, gen   uint64
		op, cause string
		want      mallerr.Code
	}{
		{"zero id", 0, 3, "ops", "r", mallerr.CodeInvalidParam},
		{"empty operator", f.OutboxID, 3, "", "r", mallerr.CodeInvalidParam},
		{"long operator", f.OutboxID, 3, strings.Repeat("a", 129), "r", mallerr.CodeInvalidParam},
		{"empty reason", f.OutboxID, 3, "ops", "", mallerr.CodeInvalidParam},
		{"long reason", f.OutboxID, 3, "ops", strings.Repeat("r", 513), mallerr.CodeInvalidParam},
		{"stale gen", f.OutboxID, 1, "ops", "r", mallerr.CodeIdempotencyConflict},
	} {
		err := s.RequeueManagedCreate(ctx, c.id, c.gen, c.op, c.cause)
		if err == nil {
			t.Fatalf("%s: accepted", c.name)
		}
		if code, _, ok := mallerr.FromGRPC(mallerr.ToGRPC(err)); !ok || code != c.want {
			t.Fatalf("%s: code=%v want=%v err=%v", c.name, code, c.want, err)
		}
	}
	// Nothing was mutated by any refused attempt.
	var status int8
	var generation uint64
	if err := s.DB().Raw("SELECT status,generation FROM seckill_outbox WHERE id=?", f.OutboxID).Row().Scan(&status, &generation); err != nil {
		t.Fatal(err)
	}
	if status != 3 || generation != 3 {
		t.Fatalf("unsafe attempts mutated row: status=%d gen=%d", status, generation)
	}
	var audits int64
	if err := s.DB().Table("mall_task_audits").Where("source=?", "seckill_managed_create").Count(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if audits != 0 {
		t.Fatalf("refused attempts audited: %d", audits)
	}
}

func TestTask8RequeueManagedCreateAcceptsOnlyManagedCreateKind(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	ctx := context.Background()
	for _, kind := range []string{"", "managed_restock", "promotion.prepare", "managed_create "} {
		if err := s.RequeueManagedCreateKind(ctx, kind, 1, 1, "ops", "reason"); !errors.Is(err, store.ErrManagedKindUnsupported) {
			t.Fatalf("kind=%q err=%v", kind, err)
		}
	}
}
