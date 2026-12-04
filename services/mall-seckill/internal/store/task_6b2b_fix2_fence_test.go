package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

// fix2Candidate reads the raw managed create row as a ManagedOutboxRow candidate.
func fix2Candidate(t *testing.T, s *Store, id uint64) ManagedOutboxRow {
	t.Helper()
	var row ManagedOutboxRow
	if err := s.db.Raw(`SELECT id,voucher_no,payload,status,next_run_at,generation,lease_owner,lease_until,dependency_attempts
FROM seckill_outbox WHERE id=? AND kind=?`, id, OutboxCreateOrder).Scan(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

// fix2SeedRow inserts a pending managed create row directly (no activity/ticket),
// so the fence helpers can be driven in isolation. Only an owned schema is used.
func fix2SeedRow(t *testing.T, s *Store, voucher string, payload string) uint64 {
	t.Helper()
	if err := s.db.Exec("INSERT INTO seckill_outbox (voucher_no,kind,payload,next_run_at,status) VALUES (?,?,?,?,1)", voucher, OutboxCreateOrder, payload, time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	var id uint64
	if err := s.db.Raw("SELECT id FROM seckill_outbox WHERE voucher_no=? AND kind=?", voucher, OutboxCreateOrder).Scan(&id).Error; err != nil {
		t.Fatal(err)
	}
	return id
}

func fix2Voucher() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return "M20261201120000" + hex.EncodeToString(b[:])[:6]
}

// TestTask6b2bFix2FenceFailRefusesStaleGeneration proves failManagedCreate refuses
// a stale generation (row advanced under a winner) with ErrOutboxState and leaves
// the row untouched — it does not report a false quarantine.
func TestTask6b2bFix2FenceFailRefusesStaleGeneration(t *testing.T) {
	s, _, clean := fix2Fixture(t)
	defer clean()
	ctx := context.Background()
	voucher := fix2Voucher()
	payload := `{"voucher":"` + voucher + `","policy_version":2}`
	id := fix2SeedRow(t, s, voucher, payload)
	// Advance generation under a concurrent winner (generation 5) with an active lease.
	if err := s.db.Exec("UPDATE seckill_outbox SET generation=5, lease_owner='winner', lease_until=? WHERE id=?", time.Now().Add(time.Minute).UnixMilli(), id).Error; err != nil {
		t.Fatal(err)
	}
	stale := fix2Candidate(t, s, id)
	stale.Generation = 0 // stale caller saw generation 0
	err := s.failManagedCreate(ctx, stale, time.Now(), errors.New("stale conflict"))
	if !errors.Is(err, ErrOutboxState) {
		t.Fatalf("stale fail err=%v want ErrOutboxState", err)
	}
	var status int8
	var gen uint64
	var owner string
	if err := s.db.Raw("SELECT status,generation,lease_owner FROM seckill_outbox WHERE id=?", id).Row().Scan(&status, &gen, &owner); err != nil {
		t.Fatal(err)
	}
	if status != 1 || gen != 5 || owner != "winner" {
		t.Fatalf("stale fail mutated winner: status=%d gen=%d owner=%q", status, gen, owner)
	}
}

// TestTask6b2bFix2FenceFailRefusesActiveLeaseAndRawMismatch proves the fail/defer
// fences refuse when a lease is active or the caller's raw differs from the row.
func TestTask6b2bFix2FenceFailRefusesActiveLeaseAndRawMismatch(t *testing.T) {
	s, _, clean := fix2Fixture(t)
	defer clean()
	ctx := context.Background()
	voucher := fix2Voucher()
	payload := `{"voucher":"` + voucher + `","policy_version":2}`
	id := fix2SeedRow(t, s, voucher, payload)
	cand := fix2Candidate(t, s, id)
	now := time.Now()
	// Active lease blocks both fail and defer.
	if err := s.db.Exec("UPDATE seckill_outbox SET lease_owner='active', lease_until=? WHERE id=?", now.Add(time.Minute).UnixMilli(), id).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.failManagedCreate(ctx, cand, now, errors.New("x")); !errors.Is(err, ErrOutboxState) {
		t.Fatalf("active-lease fail err=%v", err)
	}
	if err := s.deferManagedNotReady(ctx, cand, now, errors.New("x")); !errors.Is(err, ErrOutboxState) {
		t.Fatalf("active-lease defer err=%v", err)
	}
	// Clear lease; a raw mismatch (stale caller payload) still refuses.
	if err := s.db.Exec("UPDATE seckill_outbox SET lease_owner='', lease_until=0 WHERE id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	mismatch := cand
	mismatch.Payload = []byte(`{"voucher":"` + voucher + `","policy_version":2,"extra":1}`)
	if err := s.failManagedCreate(ctx, mismatch, now, errors.New("x")); !errors.Is(err, ErrOutboxState) {
		t.Fatalf("raw-mismatch fail err=%v", err)
	}
	var status int8
	if err := s.db.Raw("SELECT status FROM seckill_outbox WHERE id=?", id).Scan(&status).Error; err != nil {
		t.Fatal(err)
	}
	if status != 1 {
		t.Fatalf("raw-mismatch fail quarantined row: status=%d", status)
	}
	// A matching fail (no lease) quarantines the row; it returns the conflict cause
	// (not ErrOutboxState) to surface the real payload problem.
	if err := s.failManagedCreate(ctx, cand, now, errors.New("real conflict")); errors.Is(err, ErrOutboxState) {
		t.Fatalf("matching fail unexpectedly refused: %v", err)
	}
	if err := s.db.Raw("SELECT status FROM seckill_outbox WHERE id=?", id).Scan(&status).Error; err != nil {
		t.Fatal(err)
	}
	if status != 3 {
		t.Fatalf("matching fail status=%d want 3", status)
	}
}
