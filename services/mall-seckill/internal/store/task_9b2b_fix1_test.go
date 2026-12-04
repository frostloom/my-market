package store_test

// Task9b2b fix round 1 focused tests (seckill store). Real behaviour tests written
// BEFORE the production fix for I5 (batch/phase3 budgets + bulk verification),
// I6 (confirm lock order), and I7 (freeze audit preserved + append-only audit).

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	mysqldrv "github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

// deadlineCapturingClient records the deadline of every RPC it receives and the
// order of calls, so a test can prove each RPC gets its own 5s budget under a
// longer parent.
type deadlineCapturingClient struct {
	mu        sync.Mutex
	deadlines []time.Time
	calls     []string
	failOn    string
}

func (c *deadlineCapturingClient) NormalizeLegacySeckillOrder(ctx context.Context, req *mallv1.NormalizeLegacySeckillOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
	c.mu.Lock()
	if dl, ok := ctx.Deadline(); ok {
		c.deadlines = append(c.deadlines, dl)
	}
	c.calls = append(c.calls, req.GetOrderNo())
	c.mu.Unlock()
	if c.failOn != "" && req.GetOrderNo() == c.failOn {
		return nil, errors.New("transient order rpc failure")
	}
	return &mallv1.OrderReply{OrderNo: req.GetOrderNo(), Status: "created"}, nil
}

var _ store.NormalizeClient = (*deadlineCapturingClient)(nil)

// seedFrozenGateFor writes a closed+frozen gate with zero pending in the private
// miniredis so requireLegacyDrained passes.
func seedFrozenGateFor(t *testing.T, rdb *redis.Client, activityID uint64) {
	t.Helper()
	if err := rdb.HSet(context.Background(), seckill.MetaKey(activityID), "status", "3", "frozen", "1").Err(); err != nil {
		t.Fatalf("seed frozen gate: %v", err)
	}
}

// TestTask9b2bFix1BatchBudgetExceedsLifecycle proves the batch is NOT bound by the
// shared 5s lifecycle context. Under a longer parent, each RPC receives its OWN
// fresh ~5s child budget, so the captured child deadlines increase monotonically
// across calls (a single 5s parent would pin every child to the same deadline).
func TestTask9b2bFix1BatchBudgetExceedsLifecycle(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	f := seedBatchActivity(t, s, 5, 1)
	seedFrozenGateFor(t, rdb, f.activityID)
	client := &deadlineCapturingClient{}
	wrapped := &seedingClient{inner: client, seed: func(t *testing.T, orderNo string) { seedOrderForVoucher(t, s, f, orderNo, true) }, t: t}
	report, err := s.NormalizeLegacyBatch(ctx, f.activityID, wrapped, 100)
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if report.Normalized != 5 || !report.Phase3Ready {
		t.Fatalf("report=%+v", report)
	}
	if len(client.deadlines) != 5 {
		t.Fatalf("rpc deadline samples=%d want 5", len(client.deadlines))
	}
	// Each child is a fresh ~5s budget (never the parent's 90s).
	for _, dl := range client.deadlines {
		if time.Until(dl) > 10*time.Second {
			t.Fatalf("rpc deadline %s is not a ~5s child budget", time.Until(dl))
		}
	}
	// Strictly increasing deadlines prove a fresh per-RPC budget, i.e. the batch is
	// NOT sharing one 5s lifecycle context (which would pin all children equal).
	increasing := true
	for i := 1; i < len(client.deadlines); i++ {
		if !client.deadlines[i].After(client.deadlines[i-1]) {
			increasing = false
			break
		}
	}
	if !increasing {
		t.Fatalf("rpc deadlines are not fresh per-call budgets: %v", client.deadlines)
	}
}

// TestTask9b2bFix1BatchCallerDeadlineWins proves a caller deadline shorter than the
// batch budget is respected: the batch returns before completing a large page.
func TestTask9b2bFix1BatchCallerDeadlineWins(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	f := seedBatchActivity(t, s, 40, 1)
	seedFrozenGateFor(t, rdb, f.activityID)
	client := &deadlineCapturingClient{}
	wrapped := &seedingClient{inner: client, seed: func(t *testing.T, orderNo string) { seedOrderForVoucher(t, s, f, orderNo, true) }, t: t}
	_, err := s.NormalizeLegacyBatch(ctx, f.activityID, wrapped, 100)
	if err == nil {
		t.Fatal("short caller deadline did not abort the batch")
	}
	if len(client.calls) >= 40 {
		t.Fatalf("caller deadline ignored: %d calls", len(client.calls))
	}
}

// TestTask9b2bFix1Phase3ValidationTimeoutKeepsBlocked proves a phase3 validation
// budget timeout does NOT flip the cutover to phase3 (no fake ready).
func TestTask9b2bFix1Phase3ValidationTimeoutKeepsBlocked(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	f := seedBatchActivity(t, s, 3, 1)
	seedFrozenGateFor(t, rdb, f.activityID)
	// One ticket is normalized, the others remain created-without-origin so phase3
	// must stay blocked even under a very short validation budget.
	client := &deadlineCapturingClient{}
	wrapped := &seedingClient{inner: client, seed: func(t *testing.T, orderNo string) {
		if orderNo == f.vouchers[0] {
			seedOrderForVoucher(t, s, f, orderNo, true)
		} else {
			seedOrderForVoucher(t, s, f, orderNo, false)
		}
	}, t: t}
	report, err := s.NormalizeLegacyBatch(context.Background(), f.activityID, wrapped, 1)
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if report.Phase3Ready {
		t.Fatalf("phase3 became ready with unresolved tickets: %+v", report)
	}
	cutover, _ := s.GetLegacyCutover(context.Background(), f.activityID)
	if cutover.Phase != store.CutoverMigrating {
		t.Fatalf("phase advanced to %d with unresolved tickets", cutover.Phase)
	}
}

// TestTask9b2bFix1ConfirmLockOrderGoodsFirst proves ConfirmLegacyOrdinaryPrice takes
// goods BEFORE the cutover: while another tx holds the goods row, the confirm must
// block on goods (not acquire the cutover first). If confirm locked the cutover
// first it would proceed past it and then block on goods, holding the cutover lock
// the whole time — the inversion the review found.
func TestTask9b2bFix1ConfirmLockOrderGoodsFirst(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	ctx := context.Background()
	id, goodsID := seedLegacyActivity(t, s, 4)
	if _, err := s.Warmup(ctx, rdb, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	s.SetManagedClock(func() time.Time { return now })
	if _, err := s.FreezeLegacy(ctx, id, store.LegacyNormalizeOwner, "freeze", now); err != nil {
		t.Fatal(err)
	}
	cutover, _ := s.GetLegacyCutover(ctx, id)
	if _, err := s.ConfirmLegacyDrain(ctx, cutover.ID, drained(0, 1)); err != nil {
		t.Fatal(err)
	}
	// Hold the goods row in a separate tx.
	hold := s.DB().Begin()
	if hold.Error != nil {
		t.Fatal(hold.Error)
	}
	if err := hold.Exec("SELECT id FROM goods WHERE id=? FOR UPDATE", goodsID).Error; err != nil {
		hold.Rollback()
		t.Fatal(err)
	}
	// The confirm runs on its own pooled connection (separate from `hold`).
	done := make(chan error, 1)
	go func() {
		_, err := s.ConfirmLegacyOrdinaryPrice(ctx, id, 100, store.LegacyNormalizeOwner, "op", "r")
		done <- err
	}()
	// While goods is held, the confirm must block ON GOODS and must NOT hold the
	// cutover lock. Poll with FOR UPDATE NOWAIT: if the cutover is ever lock-held by
	// the confirm (the inversion), NOWAIT returns error 3572. A correctly ordered
	// confirm is stuck on goods and never touches the cutover, so every probe here
	// acquires it immediately.
	deadline := time.Now().Add(2 * time.Second)
	sawLocked := false
	for time.Now().Before(deadline) {
		probe := s.DB().Begin()
		if probe.Error != nil {
			t.Fatal(probe.Error)
		}
		err := probe.Exec("SELECT id FROM mall_legacy_cutovers WHERE activity_id=? FOR UPDATE NOWAIT", id).Error
		probe.Rollback()
		if err != nil {
			var me *mysqldrv.MySQLError
			if errors.As(err, &me) && me.Number == 3572 {
				sawLocked = true
				break
			}
			t.Fatalf("cutover NOWAIT probe unexpected error: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sawLocked {
		hold.Rollback()
		<-done
		t.Fatal("confirm holds the cutover lock while blocked on goods (lock inversion)")
	}
	if err := hold.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("confirm after goods released: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("confirm did not finish")
	}
}

// TestTask9b2bFix1ConfirmPreservesFreezeAuditAndAppends proves the confirmation no
// longer overwrites the freeze operator/reason and appends one audit row; a repeat
// confirmation appends nothing new.
func TestTask9b2bFix1ConfirmPreservesFreezeAuditAndAppends(t *testing.T) {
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
	frozen, err := s.FreezeLegacy(ctx, id, store.LegacyNormalizeOwner, "freeze-reason", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmLegacyDrain(ctx, frozen.ID, drained(0, 1)); err != nil {
		t.Fatal(err)
	}
	confirmed, err := s.ConfirmLegacyOrdinaryPrice(ctx, id, 100, store.LegacyNormalizeOwner, "confirm-op", "confirm-reason")
	if err != nil {
		t.Fatal(err)
	}
	// The freeze audit fields are preserved on the row.
	if confirmed.Operator != frozen.Operator || confirmed.Reason != frozen.Reason {
		t.Fatalf("freeze audit overwritten: op=%q reason=%q want %q/%q", confirmed.Operator, confirmed.Reason, frozen.Operator, frozen.Reason)
	}
	// Exactly one price-confirm audit row.
	var audits int64
	if err := s.DB().Table("mall_task_audits").Where("source=? AND message_id=?", "mall_legacy_cutovers", "legacy.price_confirm:"+itoaU64(frozen.ID)).Count(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("price-confirm audit rows=%d want 1", audits)
	}
	// Repeat confirmation with the same price: no new audit, no mutation.
	if _, err := s.ConfirmLegacyOrdinaryPrice(ctx, id, 100, store.LegacyNormalizeOwner, "confirm-op2", "confirm-reason2"); err != nil {
		t.Fatalf("idempotent confirm: %v", err)
	}
	if err := s.DB().Table("mall_task_audits").Where("source=? AND message_id=?", "mall_legacy_cutovers", "legacy.price_confirm:"+itoaU64(frozen.ID)).Count(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("repeat confirm appended audits=%d want 1", audits)
	}
}

// TestTask9b2bFix1Phase3AppendsAudit proves the phase2→3 transition appends exactly
// one normalized_ready audit row.
func TestTask9b2bFix1Phase3AppendsAudit(t *testing.T) {
	s, rdb, cleanup := storetest.New(t)
	defer cleanup()
	s.SetCutoverRedis(rdb)
	f := seedBatchActivity(t, s, 2, 1)
	seedFrozenGateFor(t, rdb, f.activityID)
	client := &deadlineCapturingClient{}
	wrapped := &seedingClient{inner: client, seed: func(t *testing.T, orderNo string) { seedOrderForVoucher(t, s, f, orderNo, true) }, t: t}
	report, err := s.NormalizeLegacyBatch(context.Background(), f.activityID, wrapped, 100)
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if !report.Phase3Ready {
		t.Fatalf("phase3 not ready: %+v", report)
	}
	var audits int64
	if err := s.DB().Table("mall_task_audits").Where("source=? AND message_id=?", "mall_legacy_cutovers", "legacy.normalized_ready:"+itoaU64(f.cutoverID)).Count(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("normalized_ready audit rows=%d want 1", audits)
	}
}

func itoaU64(v uint64) string {
	if v == 0 {
		return "0"
	}
	var b []byte
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	return string(b)
}
