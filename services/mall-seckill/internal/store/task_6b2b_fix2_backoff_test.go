package store_test

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestTask6b2bFix2DependencyBackoffFromFinishInstant proves the dependency backoff
// is anchored at the finish instant (fresh clock after the RPC), not the batch/pass
// start: a finish sampled 45s after claim sets next_run_at ≈ finish+backoff, not
// claim+backoff.
func TestTask6b2bFix2DependencyBackoffFromFinishInstant(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9761, 5, 8901, 161)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	start := time.Now()
	clock.Set(start)
	receipt, err := s.ClaimManagedCreate(ctx, task6b2bPull(t, s, start)[0], start)
	if err != nil || receipt == nil {
		t.Fatalf("claim: %v", err)
	}
	// The RPC took 20s (within the 30s lease): finish samples a clock 20s after claim.
	finish := start.Add(20 * time.Second)
	clock.Set(finish)
	if err := s.FinishManagedCreate(ctx, receipt, nil, errors.New("authority unavailable"), finish); err != nil {
		t.Fatalf("finish: %v", err)
	}
	var nextRun time.Time
	if err := s.DB().Raw("SELECT next_run_at FROM seckill_outbox WHERE voucher_no=? AND kind=1", f.Event.Voucher).Row().Scan(&nextRun); err != nil {
		t.Fatal(err)
	}
	// dependency_attempts is 1 → backoff 2s; next ≈ finish+2s, well after start+2s.
	if nextRun.Before(finish) {
		t.Fatalf("backoff anchored before finish instant: next=%v finish=%v", nextRun, finish)
	}
	if nextRun.Before(start.Add(19 * time.Second)) {
		t.Fatalf("backoff anchored at batch start, not finish: next=%v start=%v", nextRun, start)
	}
}
