package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// task6b2bClock is a mutable fake clock wired into the store so Claim/Finish
// sample a deterministic fresh instant (the store re-samples after lock waits).
type task6b2bClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *task6b2bClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *task6b2bClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// task6b2bFixture seeds one fully accepted managed intent on an owned schema and
// returns it with the store. The fixture never uses the public admission path.
func task6b2bFixture(t *testing.T, goodsID uint64, quantity int32, tenant uint64, seq int) (storetest.ManagedFixture, *store.Store) {
	t.Helper()
	f, s, _ := task6b2bFixtureClock(t, goodsID, quantity, tenant, seq)
	return f, s
}

// task6b2bFixtureClock is task6b2bFixture that also returns the injected clock so
// a test can advance the store's fresh instant alongside its own `now`.
func task6b2bFixtureClock(t *testing.T, goodsID uint64, quantity int32, tenant uint64, seq int) (storetest.ManagedFixture, *store.Store, *task6b2bClock) {
	t.Helper()
	s, rdb, clean := storetest.New(t)
	t.Cleanup(clean)
	accepted := time.Now().Add(-30 * time.Second).Truncate(time.Millisecond)
	f := storetest.SeedManagedIntent(t, s, rdb, goodsID, 1, 0, 1000, quantity, tenant, storetest.ManagedVoucher(seq), accepted)
	// Managed worker paths are gated by the explicit deployment switch.
	s.SetManagedTasksEnabled(true)
	clock := &task6b2bClock{now: time.Now()}
	s.SetManagedClock(clock.Now)
	return f, s, clock
}

func task6b2bSibling(t *testing.T, s *store.Store) *store.Store {
	t.Helper()
	dialector, ok := s.DB().Dialector.(*gormmysql.Dialector)
	if !ok {
		t.Fatal("unexpected dialector")
	}
	other, err := store.OpenStore(dialector.Config.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	})
	return other
}

func task6b2bLeaseRow(t *testing.T, s *store.Store, voucher string) (generation, dependency uint64, owner string, until int64, status int8, retry int) {
	t.Helper()
	err := s.DB().Raw("SELECT generation,dependency_attempts,lease_owner,lease_until,status,retry_count FROM seckill_outbox WHERE voucher_no=? AND kind=1", voucher).
		Row().Scan(&generation, &dependency, &owner, &until, &status, &retry)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func task6b2bPull(t *testing.T, s *store.Store, now time.Time) []store.ManagedOutboxRow {
	t.Helper()
	rows, err := s.PullManagedCreate(context.Background(), now, 100)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestTask6b2bClaimDoesNotHoldLocksAcrossRPC proves claim commits before the
// authority call: a peer transaction can lock goods/activity/outbox immediately.
func TestTask6b2bClaimDoesNotHoldLocksAcrossRPC(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9621, 5, 7301, 1)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	now := time.Now()
	clock.Set(now)
	rows := task6b2bPull(t, s, now)
	if len(rows) != 1 {
		t.Fatalf("managed pull=%d", len(rows))
	}
	beforeAllocation, beforeSold := task6b2bCounters(t, s, f.Activity.ID)
	receipt, err := s.ClaimManagedCreate(ctx, rows[0], now)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if receipt == nil || len(receipt.Owner) != 32 || receipt.Generation != 1 || receipt.Voucher != f.Event.Voucher {
		t.Fatalf("receipt=%+v", receipt)
	}
	gen, dep, owner, until, status, _ := task6b2bLeaseRow(t, s, f.Event.Voucher)
	if gen != 1 || dep != 1 || owner != receipt.Owner || until != now.Add(30*time.Second).UnixMilli() || status != 1 {
		t.Fatalf("lease row gen=%d dep=%d owner=%q until=%d status=%d", gen, dep, owner, until, status)
	}
	afterAllocation, afterSold := task6b2bCounters(t, s, f.Activity.ID)
	if beforeAllocation != afterAllocation || beforeSold != afterSold {
		t.Fatal("claim mutated counters/stock")
	}
	// A peer transaction must acquire all three anchors without waiting on claim.
	peer := task6b2bSibling(t, s)
	locked := make(chan error, 1)
	go func() {
		tx := peer.DB().Begin()
		if tx.Error != nil {
			locked <- tx.Error
			return
		}
		for _, lock := range []struct {
			q   string
			arg uint64
		}{{"SELECT id FROM goods WHERE id=? FOR UPDATE", f.Event.GoodsID}, {"SELECT id FROM seckill_activities WHERE id=? FOR UPDATE", f.Activity.ID}, {"SELECT id FROM seckill_outbox WHERE id=? FOR UPDATE", rows[0].ID}} {
			var id uint64
			if err := tx.Raw(lock.q, lock.arg).Row().Scan(&id); err != nil {
				_ = tx.Rollback()
				locked <- err
				return
			}
		}
		locked <- tx.Rollback().Error
	}()
	select {
	case err := <-locked:
		if err != nil {
			t.Fatalf("peer lock failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("claim retained SQL locks past its transaction")
	}
}

func task6b2bCounters(t *testing.T, s *store.Store, activityID uint64) (reserved, sold int64) {
	t.Helper()
	if err := s.DB().Raw("SELECT reserved FROM mall_inventory_allocations WHERE activity_id=?", activityID).Scan(&reserved).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Raw("SELECT sold_stock FROM seckill_activities WHERE id=?", activityID).Scan(&sold).Error; err != nil {
		t.Fatal(err)
	}
	return reserved, sold
}

func TestTask6b2bExpiredLeaseFencesOldOwner(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9622, 5, 7302, 2)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	now := time.Now()
	clock.Set(now)
	first, err := s.ClaimManagedCreate(ctx, task6b2bPull(t, s, now)[0], now)
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	later := now.Add(31 * time.Second)
	clock.Set(later)
	rows := task6b2bPull(t, s, later)
	if len(rows) != 1 || rows[0].Generation != 1 {
		t.Fatalf("expired lease not repullable: %+v", rows)
	}
	second, err := s.ClaimManagedCreate(ctx, rows[0], later)
	if err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if second.Owner == first.Owner || second.Generation != first.Generation+1 {
		t.Fatalf("reclaim=%+v first=%+v", second, first)
	}
	reply := task6b2bReply(t, f.Event)
	if err := s.FinishManagedCreate(ctx, first, reply, nil, later); !errors.Is(err, store.ErrOutboxState) {
		t.Fatalf("stale owner finish err=%v", err)
	}
	if _, _, _, _, status, _ := task6b2bLeaseRow(t, s, f.Event.Voucher); status != 1 {
		t.Fatal("stale owner changed state")
	}
	if err := s.FinishManagedCreate(ctx, second, reply, nil, later); err != nil {
		t.Fatalf("new owner finish: %v", err)
	}
	if _, _, _, _, status, _ := task6b2bLeaseRow(t, s, f.Event.Voucher); status != 2 {
		t.Fatal("new owner did not complete")
	}
	if len(task6b2bPull(t, s, later.Add(time.Minute))) != 0 {
		t.Fatal("done intent repulled")
	}
}

// task6b2bReply builds a valid authority create reply for the frozen event: the
// promotion amount, D = frozen end, and payment deadline = D+30min.
func task6b2bReply(t *testing.T, ev seckill.OrderEvent) *mallv1.OrderReply {
	t.Helper()
	D := ev.EndAtMs
	return &mallv1.OrderReply{
		OrderNo: ev.Voucher, Status: "created", AmountCent: ev.PriceCent,
		Quote: &mallv1.OrderQuote{Version: 1, Phase: "promotion", AmountCent: ev.PriceCent, DiscountDeadlineMs: D, PaymentDeadlineMs: D + 30*60*1000},
	}
}

func TestTask6b2bDependencyRetriesStayPendingPastFive(t *testing.T) {
	f, s, clock := task6b2bFixtureClock(t, 9623, 5, 7303, 3)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	now := time.Now()
	for i := 0; i < 7; i++ {
		clock.Set(now)
		rows := task6b2bPull(t, s, now)
		if len(rows) != 1 {
			t.Fatalf("attempt %d pull=%d", i, len(rows))
		}
		receipt, err := s.ClaimManagedCreate(ctx, rows[0], now)
		if err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
		if err := s.FinishManagedCreate(ctx, receipt, nil, errors.New("authority unavailable"), now); err != nil {
			t.Fatalf("dependency finish %d: %v", i, err)
		}
		now = now.Add(6 * time.Minute)
	}
	gen, dep, owner, _, status, retry := task6b2bLeaseRow(t, s, f.Event.Voucher)
	if status != 1 || dep != 7 || retry != 0 || gen != 7 || owner != "" {
		t.Fatalf("dependency retries gen=%d dep=%d retry=%d status=%d owner=%q", gen, dep, retry, status, owner)
	}
}

func TestTask6b2bCorruptPayloadDurablyFailed(t *testing.T) {
	for name, mutate := range map[string]func(*storetest.ManagedFixture) string{
		"conflict": func(f *storetest.ManagedFixture) string {
			bad := f.Event
			bad.TenantID++
			b, err := json.Marshal(bad)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		},
		"unknown_field": func(f *storetest.ManagedFixture) string {
			b, err := json.Marshal(f.Event)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(b, &fields); err != nil {
				t.Fatal(err)
			}
			fields["surprise"] = 1
			b, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, s := task6b2bFixture(t, 9624, 5, 7304, 4)
			f.AcceptManagedTicket(t, s)
			ctx := context.Background()
			now := time.Now()
			raw := mutate(&f)
			if err := s.DB().Exec("UPDATE seckill_outbox SET payload=? WHERE id=?", raw, f.OutboxID).Error; err != nil {
				t.Fatal(err)
			}
			candidate := task6b2bCandidate(t, s, f.OutboxID)
			_, err := s.ClaimManagedCreate(ctx, candidate, now)
			if !errors.Is(err, store.ErrManagedPayloadConflict) {
				t.Fatalf("corrupt payload err=%v", err)
			}
			if _, _, _, _, status, _ := task6b2bLeaseRow(t, s, f.Event.Voucher); status != 3 {
				t.Fatal("corrupt payload not durably failed")
			}
			var last, retained string
			s.DB().Raw("SELECT last_error FROM seckill_outbox WHERE id=?", f.OutboxID).Scan(&last)
			s.DB().Raw("SELECT payload FROM seckill_outbox WHERE id=?", f.OutboxID).Scan(&retained)
			if last == "" || !task6b2bSameJSON(t, retained, raw) {
				t.Fatalf("failed row lost cause/raw: %q %q", last, retained)
			}
		})
	}
}

func TestTask6b2bIncompletePolicy2StaysNotReady(t *testing.T) {
	f, s := task6b2bFixture(t, 9625, 5, 7305, 5)
	f.AcceptManagedTicket(t, s)
	ctx := context.Background()
	now := time.Now()
	var stored []byte
	if err := s.DB().Raw("SELECT payload FROM seckill_outbox WHERE id=?", f.OutboxID).Row().Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(stored, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "start_at_ms")
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_outbox SET payload=? WHERE id=?", string(raw), f.OutboxID).Error; err != nil {
		t.Fatal(err)
	}
	_, err = s.ClaimManagedCreate(ctx, task6b2bPull(t, s, now)[0], now)
	if !errors.Is(err, store.ErrManagedNotReady) {
		t.Fatalf("incomplete policy2 err=%v", err)
	}
	if _, _, _, _, status, _ := task6b2bLeaseRow(t, s, f.Event.Voucher); status != 1 {
		t.Fatal("incomplete policy2 not left visible/pending")
	}
}

// TestTask6b2bLeaseMigrationLayout covers old/new/partial checked migration.
func TestTask6b2bLeaseMigrationLayout(t *testing.T) {
	s, _, clean := storetest.New(t)
	defer clean()
	var name string
	if err := s.DB().Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
		t.Fatal(err)
	}
	var fresh int
	if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='seckill_outbox' AND column_name IN ('generation','lease_owner','lease_until','dependency_attempts')").Scan(&fresh).Error; err != nil {
		t.Fatal(err)
	}
	if fresh != 4 {
		t.Fatalf("fresh lease columns=%d want=4", fresh)
	}
	if err := s.DB().Exec("ALTER TABLE seckill_outbox DROP INDEX idx_lease_generation, DROP COLUMN generation, DROP COLUMN lease_owner, DROP COLUMN lease_until, DROP COLUMN dependency_attempts").Error; err != nil {
		t.Fatal(err)
	}
	output, writes, err := task2SQLScript(t, name)
	if err != nil {
		t.Fatalf("old lease layout rejected: %v %s", err, output)
	}
	if _, err := os.Stat(writes); err != nil {
		t.Fatalf("old layout did not apply alter-009: %v %s", err, output)
	}
	var after int
	if err := s.DB().Raw("SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='seckill_outbox' AND column_name IN ('generation','lease_owner','lease_until','dependency_attempts')").Scan(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after != 4 {
		t.Fatalf("migration lease columns=%d", after)
	}
	output, writes, err = task2SQLScript(t, name)
	if err != nil {
		t.Fatalf("new lease layout rejected: %v %s", err, output)
	}
	if _, err := os.Stat(writes); !os.IsNotExist(err) {
		t.Fatalf("idempotent lease run wrote DDL: %v %s", err, output)
	}
}

func TestTask6b2bLeaseMigrationRejectsPartialBeforeDDL(t *testing.T) {
	for name, mutation := range map[string]string{
		"missing_generation": "ALTER TABLE seckill_outbox DROP COLUMN generation",
		"wrong_type":         "ALTER TABLE seckill_outbox MODIFY lease_until INT NOT NULL DEFAULT 0",
		"wrong_default":      "ALTER TABLE seckill_outbox ALTER COLUMN dependency_attempts SET DEFAULT 1",
		"wrong_collation":    "ALTER TABLE seckill_outbox MODIFY lease_owner VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL DEFAULT ''",
		"index_only":         "ALTER TABLE seckill_outbox DROP INDEX idx_lease_generation",
		"wrong_index":        "ALTER TABLE seckill_outbox DROP INDEX idx_lease_generation, ADD KEY idx_lease_generation (generation,lease_until)",
	} {
		t.Run(name, func(t *testing.T) {
			s, _, clean := storetest.New(t)
			defer clean()
			var schema string
			if err := s.DB().Raw("SELECT DATABASE()").Scan(&schema).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB().Exec(mutation).Error; err != nil {
				t.Fatal(err)
			}
			output, writes, err := task2SQLScript(t, schema)
			if err == nil {
				t.Fatalf("partial lease layout accepted: %s", output)
			}
			if _, err := os.Stat(writes); !os.IsNotExist(err) {
				t.Fatalf("partial lease layout wrote DDL: %v %s", err, output)
			}
		})
	}
}

func task6b2bCandidate(t *testing.T, s *store.Store, id uint64) store.ManagedOutboxRow {
	t.Helper()
	var row store.ManagedOutboxRow
	err := s.DB().Raw("SELECT id,voucher_no,payload,status,next_run_at,generation,lease_owner,lease_until,dependency_attempts FROM seckill_outbox WHERE id=?", id).Scan(&row).Error
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func task6b2bSameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var va, vb any
	if err := json.Unmarshal([]byte(a), &va); err != nil {
		return false
	}
	if err := json.Unmarshal([]byte(b), &vb); err != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

var _ = gorm.ErrRecordNotFound
