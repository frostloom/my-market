package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"gorm.io/gorm"
)

// TestTask6b2bFix2ClaimPreparingOrState4IsNotReady proves an activity in
// preparing(1) or recovery_blocked(4) yields ErrManagedNotReady (pending, no lease,
// zero counters/RPC), never a durable payload conflict.
func TestTask6b2bFix2ClaimPreparingOrState4IsNotReady(t *testing.T) {
	for name, state := range map[string]int{"preparing": 1, "recovery_blocked": 4} {
		t.Run(name, func(t *testing.T) {
			f, s, clock := task6b2bFixtureClock(t, 9731, 5, 8601, 131)
			f.AcceptManagedTicket(t, s)
			ctx := context.Background()
			now := time.Now()
			clock.Set(now)
			if err := s.DB().Exec("UPDATE seckill_activities SET promotion_state=? WHERE id=?", state, f.Activity.ID).Error; err != nil {
				t.Fatal(err)
			}
			beforeStatus, beforeGen, _, beforeRaw := task6b2bStatus(t, s, f.Event.Voucher)
			beforeReserved, beforeSold := task6b2bCounters(t, s, f.Activity.ID)
			candidate := task6b2bCandidate(t, s, f.OutboxID)
			_, err := s.ClaimManagedCreate(ctx, candidate, now)
			if !errors.Is(err, store.ErrManagedNotReady) {
				t.Fatalf("%s err=%v want not-ready", name, err)
			}
			afterStatus, afterGen, afterOwner, afterRaw := task6b2bStatus(t, s, f.Event.Voucher)
			// Not-ready defers (next_run_at bumped) but keeps status=1, generation, raw.
			if afterStatus != beforeStatus || afterGen != beforeGen || afterOwner != "" || afterRaw != beforeRaw {
				t.Fatalf("%s not-ready mutated row: status=%d gen=%d owner=%q", name, afterStatus, afterGen, afterOwner)
			}
			if r, sd := task6b2bCounters(t, s, f.Activity.ID); r != beforeReserved || sd != beforeSold {
				t.Fatalf("%s not-ready mutated counters", name)
			}
		})
	}
}

// TestTask6b2bFix2ClaimDependencyPrepareSQLErrorRetryable proves a transient SQL
// error reading the prepare intent propagates raw (retryable), leaving the valid
// intent pending/raw/generation unchanged — never durably failed.
func TestTask6b2bFix2ClaimDependencyPrepareSQLErrorRetryable(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9732, 5, 8602, 132)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	now := time.Now()
	clock.Set(now)
	beforeStatus, beforeGen, _, beforeRaw := task6b2bStatus(t, s, f.Event.Voucher)
	fired := false
	if err := s.DB().Callback().Query().Before("gorm:query").Register("fix2:prepare", func(tx *gorm.DB) {
		if !fired && tx.Statement.Table == "mall_message_outbox" {
			fired = true
			tx.AddError(errors.New("prepare read dependency down"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer s.DB().Callback().Query().Remove("fix2:prepare")
	candidate := task6b2bCandidate(t, s, f.OutboxID)
	_, err := s.ClaimManagedCreate(ctx, candidate, now)
	if !fired {
		t.Fatal("prepare read not reached")
	}
	if err == nil || errors.Is(err, store.ErrManagedPayloadConflict) || errors.Is(err, store.ErrManagedNotReady) {
		t.Fatalf("prepare SQL error must be retryable, got %v", err)
	}
	afterStatus, afterGen, afterOwner, afterRaw := task6b2bStatus(t, s, f.Event.Voucher)
	if afterStatus != beforeStatus || afterGen != beforeGen || afterOwner != "" || afterRaw != beforeRaw {
		t.Fatalf("prepare SQL error mutated valid intent: status=%d gen=%d", afterStatus, afterGen)
	}
}

// TestTask6b2bFix2StaleFailAndDeferCannotKillWinner is in task_6b2b_fix2_fence_test.go
// (package store) because it drives the private failManagedCreate/deferManagedNotReady
// helpers directly, without adding a public test-only API.
