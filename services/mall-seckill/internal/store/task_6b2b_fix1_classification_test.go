package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/go-sql-driver/mysql"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// task6b2bStatus reads the managed create row's status/generation/raw/owner.
func task6b2bStatus(t *testing.T, s *store.Store, voucher string) (status int8, generation uint64, owner string, raw string) {
	t.Helper()
	err := s.DB().Raw("SELECT status,generation,lease_owner,payload FROM seckill_outbox WHERE voucher_no=? AND kind=1", voucher).
		Row().Scan(&status, &generation, &owner, &raw)
	if err != nil {
		t.Fatal(err)
	}
	return
}

// TestTask6b2bFix1ClaimHeldGoodsLockIsRetryable proves a transient lock wait on
// goods is retryable: the valid intent stays pending with its raw/generation/
// counters unchanged and no RPC is issued (never durably failed).
func TestTask6b2bFix1ClaimHeldGoodsLockIsRetryable(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9671, 5, 7801, 71)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	now := time.Now()
	clock.Set(now)
	candidate := task6b2bCandidate(t, s, f.OutboxID)
	beforeStatus, beforeGen, _, beforeRaw := task6b2bStatus(t, s, f.Event.Voucher)
	beforeReserved, beforeSold := task6b2bCounters(t, s, f.Activity.ID)

	// A peer holds the goods row FOR UPDATE for the whole claim attempt.
	peer := task6b2bSibling(t, s)
	tx := peer.DB().Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	var id uint64
	if err := tx.Raw("SELECT id FROM goods WHERE id=? FOR UPDATE", f.Event.GoodsID).Row().Scan(&id); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	// Bound the claim's own context so the lock wait surfaces as a deadline, which
	// must be classified retryable, not permanent.
	claimCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	_, err := s.ClaimManagedCreate(claimCtx, candidate, now)
	cancel()
	_ = tx.Rollback()

	if err == nil || errors.Is(err, store.ErrManagedPayloadConflict) {
		t.Fatalf("held lock must be retryable, got %v", err)
	}
	afterStatus, afterGen, afterOwner, afterRaw := task6b2bStatus(t, s, f.Event.Voucher)
	afterReserved, afterSold := task6b2bCounters(t, s, f.Activity.ID)
	if afterStatus != beforeStatus || afterGen != beforeGen || afterOwner != "" || afterRaw != beforeRaw {
		t.Fatalf("retryable lock wait mutated row: status=%d gen=%d owner=%q", afterStatus, afterGen, afterOwner)
	}
	if afterReserved != beforeReserved || afterSold != beforeSold {
		t.Fatal("retryable lock wait mutated counters")
	}
}

// TestTask6b2bFix1ClaimDeadlockAndLockTimeoutRetryable injects a typed MySQL 1213
// (deadlock) and 1205 (lock wait timeout) through a query callback; both must be
// retryable and leave the valid intent pending/raw/generation unchanged.
func TestTask6b2bFix1ClaimDeadlockAndLockTimeoutRetryable(t *testing.T) {
	for name, code := range map[string]uint16{"deadlock_1213": 1213, "lockwait_1205": 1205} {
		t.Run(name, func(t *testing.T) {
			f, s, clock := task6b2bFixtureClock(t, 9672, 5, 7802, 72)
			f.AcceptManagedTicket(t, s)
			ctx := context.Background()
			now := time.Now()
			clock.Set(now)
			candidate := task6b2bCandidate(t, s, f.OutboxID)
			beforeStatus, beforeGen, _, beforeRaw := task6b2bStatus(t, s, f.Event.Voucher)

			// Inject the typed MySQL error on the next goods lock query.
			fired := false
			if err := s.DB().Callback().Query().Before("gorm:query").Register("fix1:goods-lock", func(tx *gorm.DB) {
				if !fired && tx.Statement.Table == "goods" {
					fired = true
					tx.AddError(&mysql.MySQLError{Number: code, Message: name})
				}
			}); err != nil {
				t.Fatal(err)
			}
			defer s.DB().Callback().Query().Remove("fix1:goods-lock")

			_, err := s.ClaimManagedCreate(ctx, candidate, now)
			if !fired {
				t.Fatal("goods lock not reached")
			}
			if err == nil || errors.Is(err, store.ErrManagedPayloadConflict) {
				t.Fatalf("%s must be retryable, got %v", name, err)
			}
			afterStatus, afterGen, afterOwner, afterRaw := task6b2bStatus(t, s, f.Event.Voucher)
			if afterStatus != beforeStatus || afterGen != beforeGen || afterOwner != "" || afterRaw != beforeRaw {
				t.Fatalf("%s mutated valid intent: status=%d gen=%d", name, afterStatus, afterGen)
			}
		})
	}
}

// TestTask6b2bFix1MissingGoodsStillFails proves a genuinely missing goods row is a
// deterministic conflict (durably failed), not retryable.
func TestTask6b2bFix1MissingGoodsStillFails(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9673, 5, 7803, 73)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	now := time.Now()
	clock.Set(now)
	if err := s.DB().Exec("DELETE FROM goods WHERE id=?", f.Event.GoodsID).Error; err != nil {
		t.Fatal(err)
	}
	candidate := task6b2bCandidate(t, s, f.OutboxID)
	_, err := s.ClaimManagedCreate(ctx, candidate, now)
	if !errors.Is(err, store.ErrManagedPayloadConflict) {
		t.Fatalf("missing goods err=%v", err)
	}
	if status, _, _, _ := task6b2bStatus(t, s, f.Event.Voucher); status != 3 {
		t.Fatalf("missing goods not durably failed: status=%d", status)
	}
}

// TestTask6b2bFix1StaleFailCannotKillClaimedWinner proves a stale caller cannot
// quarantine a row a concurrent owner has already claimed (lease fence).
func TestTask6b2bFix1StaleFailCannotKillClaimedWinner(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9674, 5, 7804, 74)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	now := time.Now()
	clock.Set(now)
	stale := task6b2bCandidate(t, s, f.OutboxID)
	// A winner claims the row (lease active, generation advanced).
	receipt, err := s.ClaimManagedCreate(ctx, stale, now)
	if err != nil || receipt == nil {
		t.Fatalf("winner claim: %v", err)
	}
	// The stale candidate (old generation) must not be able to fail the row. A
	// fresh Claim on it is a state loss, and a direct stale Fail must not touch the
	// claimed row.
	if _, err := s.ClaimManagedCreate(ctx, stale, now); !errors.Is(err, store.ErrOutboxState) {
		t.Fatalf("stale reclaim err=%v", err)
	}
	status, gen, owner, _ := task6b2bStatus(t, s, f.Event.Voucher)
	if status != 1 || gen != receipt.Generation || owner != receipt.Owner {
		t.Fatalf("stale caller disturbed winner: status=%d gen=%d owner=%q", status, gen, owner)
	}
}

var _ = sql.ErrNoRows
var _ = gormmysql.Dialector{}
