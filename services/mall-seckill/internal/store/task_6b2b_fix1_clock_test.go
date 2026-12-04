package store_test

import (
	"context"
	"testing"
	"time"
)

// TestTask6b2bFix1ClaimUsesFreshClockAfterLockWait proves Claim re-samples the
// business clock after the SQL lock wait: a stale caller `now` that is already
// past the item's lease must not grant an already-expired lease. With a fresh
// store clock, the written lease_until is clock+30s (not staleNow+30s).
func TestTask6b2bFix1ClaimUsesFreshClockAfterLockWait(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9711, 5, 8401, 111)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	// The caller passes a stale "pass start" instant; the store clock is 40s ahead.
	stale := time.Now().Add(-40 * time.Second)
	fresh := time.Now()
	clock.Set(fresh)
	// The pull window must still see the row as due at `fresh`; use fresh for pull.
	rows := task6b2bPull(t, s, fresh)
	if len(rows) != 1 {
		t.Fatalf("pull=%d", len(rows))
	}
	receipt, err := s.ClaimManagedCreate(ctx, rows[0], stale)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if receipt == nil {
		t.Fatal("no receipt")
	}
	var leaseUntil int64
	if err := s.DB().Raw("SELECT lease_until FROM seckill_outbox WHERE voucher_no=? AND kind=1", f.Event.Voucher).Scan(&leaseUntil).Error; err != nil {
		t.Fatal(err)
	}
	if leaseUntil != fresh.Add(30*time.Second).UnixMilli() {
		t.Fatalf("lease_until=%d want fresh+30s=%d (stale-now lease would be %d)", leaseUntil, fresh.Add(30*time.Second).UnixMilli(), stale.Add(30*time.Second).UnixMilli())
	}
}

// TestTask6b2bFix1FinishRejectsExpiredOwner proves Finish re-samples the clock
// after reacquiring the anchor locks: an owner whose lease has expired (store
// clock advanced past lease_until) cannot complete, even if the caller passes a
// stale now that is before expiry.
func TestTask6b2bFix1FinishRejectsExpiredOwner(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9712, 5, 8402, 112)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	start := time.Now()
	clock.Set(start)
	receipt, err := s.ClaimManagedCreate(ctx, task6b2bPull(t, s, start)[0], start)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	// The store clock advances past the 30s lease; the caller still passes `start`.
	clock.Set(start.Add(31 * time.Second))
	reply := task6b2bReply(t, f.Event)
	if err := s.FinishManagedCreate(ctx, receipt, reply, nil, start); err == nil {
		t.Fatal("expired owner completed with stale now")
	}
	if status, _, owner, _ := task6b2bStatus(t, s, f.Event.Voucher); status != 1 || owner != receipt.Owner {
		t.Fatalf("expired finish mutated row: status=%d owner=%q", status, owner)
	}
}
