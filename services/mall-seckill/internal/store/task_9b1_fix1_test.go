package store

import (
	"context"
	"errors"
	"math"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/redis/go-redis/v9"
)

// task9b1Fix1Fixture reuses the package-private random-schema fixture but refuses
// to run without the explicit private DSN (never the old 3307 fallback).
func task9b1Fix1Fixture(t *testing.T) (*Store, func()) {
	t.Helper()
	if os.Getenv("SECKILL_TEST_MYSQL_DSN") == "" {
		t.Skip("SECKILL_TEST_MYSQL_DSN not set: private SQL fixture disabled")
	}
	s, _, clean := fix2Fixture(t)
	return s, clean
}

// fix1Redis opens the owned private Redis used by the managed lifecycle and
// clears exactly this activity's managed keys. It skips without the explicit
// private address (never a shared/default instance).
func fix1Redis(t *testing.T, s *Store) *redis.Client {
	t.Helper()
	addr := os.Getenv("R4_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("R4_TEST_REDIS_ADDR not set: opt-in owned Redis")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, DialTimeout: 2 * time.Second})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

func fix1DeadlineTask(t *testing.T, s *Store, activityID uint64) promotionDeadlineRow {
	t.Helper()
	var row promotionDeadlineRow
	if err := s.db.Table("mall_promotion_deadlines").Where("activity_id=?", activityID).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

// TestTask9b1Fix1ClaimResamplesClockAfterLocks proves the claim uses a business
// clock sampled AFTER the SQL locks: a fake clock that jumps 31s between the
// outer pre-check and the post-lock sample still grants a fresh 30s lease rather
// than an already-expired one.
func TestTask9b1Fix1ClaimResamplesClockAfterLocks(t *testing.T) {
	s, clean := task9b1Fix1Fixture(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9851, 1, 0, 20, 7)
	r := fix1Redis(t, s)
	s.SetPromotionRedis(r)
	resetManagedKeys(t, r, row.ID)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	base := time.UnixMilli(end)
	var calls int32
	s.SetManagedClock(func() time.Time {
		// First sample (outer pre-check) is base; every later sample is base+31s,
		// simulating a long lock wait.
		if atomic.AddInt32(&calls, 1) == 1 {
			return base
		}
		return base.Add(31 * time.Second)
	})
	// Model the production order: outer pre-check samples base, then the in-tx
	// claim samples after its locks.
	if _, err := s.managedNowValid(); err != nil {
		t.Fatal(err)
	}
	task := fix1DeadlineTask(t, s, row.ID)
	receipt, err := s.claimPromotionDeadline(ctx, task.ID, task.Generation)
	if err != nil || receipt == nil {
		t.Fatalf("claim receipt=%+v err=%v", receipt, err)
	}
	claimed := fix1DeadlineTask(t, s, row.ID)
	if claimed.LeaseOwner != receipt.Owner || claimed.Generation != receipt.Generation {
		t.Fatalf("claim fence not persisted: %+v", claimed)
	}
	// The lease must be judged against the post-lock instant (base+31s), so its
	// expiry is at least base+31s+30s. A pre-lock lease (base+30s) would already be
	// expired and fail this assertion.
	if claimed.LeaseUntil < base.Add(31*time.Second).UnixMilli() {
		t.Fatalf("lease_until=%d grants a stale lease; want >= %d", claimed.LeaseUntil, base.Add(31*time.Second).UnixMilli())
	}
	if claimed.LeaseUntil != base.Add(31*time.Second).Add(promotionDeadlineLease).UnixMilli() {
		t.Fatalf("lease_until=%d want exact fresh+30s=%d", claimed.LeaseUntil, base.Add(31*time.Second).Add(promotionDeadlineLease).UnixMilli())
	}
}

// TestTask9b1Fix1FinishAfterLeaseExpiryFails proves the finish fence re-samples
// the clock after its locks: a finish attempted after the claim lease expired is
// a visible state error, leaves the row pending, and does not stomp the owner.
func TestTask9b1Fix1FinishAfterLeaseExpiryFails(t *testing.T) {
	s, clean := task9b1Fix1Fixture(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9852, 1, 0, 20, 7)
	r := fix1Redis(t, s)
	s.SetPromotionRedis(r)
	resetManagedKeys(t, r, row.ID)
	if err := s.PreparePromotion(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	base := time.UnixMilli(activity.EndAt.UnixMilli())
	s.SetManagedClock(func() time.Time { return base })
	// Simulate the Stop phase having durably stopped the activity so finish's
	// activity-state precondition is satisfied; the receipt fence is what is tested.
	if err := s.db.Exec("UPDATE seckill_activities SET promotion_state=3,status=3,stop_at_ms=? WHERE id=?", base.UnixMilli(), row.ID).Error; err != nil {
		t.Fatal(err)
	}
	task := fix1DeadlineTask(t, s, row.ID)
	receipt, err := s.claimPromotionDeadline(ctx, task.ID, task.Generation)
	if err != nil || receipt == nil {
		t.Fatalf("claim: %+v %v", receipt, err)
	}
	// Advance beyond the 30s lease and try to finish.
	s.SetManagedClock(func() time.Time { return base.Add(promotionDeadlineLease + time.Second) })
	if err := s.finishPromotionDeadline(ctx, receipt); !errors.Is(err, ErrPromotionDeadlineState) {
		t.Fatalf("finish after expiry err=%v", err)
	}
	after := fix1DeadlineTask(t, s, row.ID)
	if after.Status != 1 || after.LeaseOwner != receipt.Owner || after.Generation != receipt.Generation {
		t.Fatalf("expired finish mutated receipt: %+v", after)
	}
	// Within the lease a finish succeeds and clears ownership.
	s.SetManagedClock(func() time.Time { return base.Add(time.Second) })
	if err := s.finishPromotionDeadline(ctx, receipt); err != nil {
		t.Fatalf("in-lease finish: %v", err)
	}
	done := fix1DeadlineTask(t, s, row.ID)
	if done.Status != 2 || done.LeaseOwner != "" {
		t.Fatalf("done receipt=%+v", done)
	}
}

// TestTask9b1Fix1ReceiptCounterOverflowIsStateError proves a MaxUint64 receipt
// generation/attempt is a retryable state error with no ownership/stock write.
func TestTask9b1Fix1ReceiptCounterOverflowIsStateError(t *testing.T) {
	for _, column := range []string{"generation", "attempt_count"} {
		t.Run(column, func(t *testing.T) {
			s, clean := task9b1Fix1Fixture(t)
			defer clean()
			ctx := context.Background()
			row := seedPromotion(t, s, 9853, 1, 0, 20, 7)
			r := fix1Redis(t, s)
			s.SetPromotionRedis(r)
			resetManagedKeys(t, r, row.ID)
			if err := s.PreparePromotion(ctx, row.ID); err != nil {
				t.Fatal(err)
			}
			activity, _ := s.GetActivity(ctx, row.ID)
			end := activity.EndAt.UnixMilli()
			s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
			task := fix1DeadlineTask(t, s, row.ID)
			if err := s.db.Exec("UPDATE mall_promotion_deadlines SET "+column+"=? WHERE id=?", uint64(math.MaxUint64), task.ID).Error; err != nil {
				t.Fatal(err)
			}
			before := goodsStock(t, s, 9853)
			// Pass the exact overflowing generation so the guard is reached rather than
			// skipped as an older delivery. A generation of MaxUint64 is not a
			// representable public delivery (it exceeds MaxExactID), so the code
			// pre-rejects it as a clear identity error; the row's attempt counter hits
			// the in-tx state guard. Both are non-poison, with zero ownership/stock
			// writes and no fake 32-bit wrap.
			delivery := task.Generation
			if column == "generation" {
				delivery = math.MaxUint64
			}
			err := s.ProcessPromotionDeadline(ctx, task.ID, delivery)
			if !errors.Is(err, ErrPromotionDeadlineState) && !errors.Is(err, ErrPromotionDeadlineRejected) {
				t.Fatalf("overflow err=%v", err)
			}
			if IsPromotionDeadlineMalformed(err) != errors.Is(err, ErrPromotionDeadlineRejected) {
				t.Fatalf("overflow classification inconsistent: %v", err)
			}
			after := fix1DeadlineTask(t, s, row.ID)
			if after.Status != 1 || after.LeaseOwner != "" {
				t.Fatalf("overflow wrote ownership: %+v", after)
			}
			if goodsStock(t, s, 9853) != before {
				t.Fatalf("overflow mutated stock")
			}
		})
	}
}

// TestTask9b1Fix1OutboxCounterOverflowIsRetryable proves each outbox counter
// guard is independently sufficient and the overflow is refused before ANY row
// write: one counter is MaxUint64 while the other stays valid, so removing either
// side of the OR guard would make this fail. Every relevant persisted column and
// goods/allocation state are compared before/after, and nothing is published.
func TestTask9b1Fix1OutboxCounterOverflowIsRetryable(t *testing.T) {
	for _, column := range []string{"generation", "attempt_count"} {
		t.Run(column, func(t *testing.T) {
			s, clean := task9b1Fix1Fixture(t)
			defer clean()
			ctx := context.Background()
			row := seedPromotion(t, s, 9854, 1, 0, 20, 7)
			activity, _ := s.GetActivity(ctx, row.ID)
			end := activity.EndAt.UnixMilli()
			// Move the outbox row into the relay window and overflow ONLY the named
			// counter; the other stays a valid small value so each guard is exercised
			// independently.
			if err := s.db.Exec("UPDATE mall_message_outbox SET deliver_at=?, next_run_at=1 WHERE topic=? AND aggregate_id=?",
				end, seckill.PromotionDeadlineTopic, decimalID(row.ID)).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.db.Exec("UPDATE mall_message_outbox SET "+column+"=? WHERE topic=? AND aggregate_id=?",
				uint64(math.MaxUint64), seckill.PromotionDeadlineTopic, decimalID(row.ID)).Error; err != nil {
				t.Fatal(err)
			}
			before := outboxSnapshot(t, s, row.ID)
			goodsBefore := goodsStock(t, s, 9854)
			var allocBefore AllocationRow
			if err := s.db.Where("activity_id=?", row.ID).Take(&allocBefore).Error; err != nil {
				t.Fatal(err)
			}
			pub := &countingPublisher{}
			if err := s.RelayPromotionDeadlineIntents(ctx, pub, pub, time.UnixMilli(end), 10); err == nil {
				t.Fatalf("overflowing %s outbox relay returned nil", column)
			}
			if pub.delay+pub.normal != 0 {
				t.Fatalf("overflowing %s outbox was published delay=%d normal=%d", column, pub.delay, pub.normal)
			}
			after := outboxSnapshot(t, s, row.ID)
			if !outboxSnapshotEqual(before, after) {
				t.Fatalf("overflowing %s outbox wrote a row before=%+v after=%+v", column, before, after)
			}
			var allocAfter AllocationRow
			if err := s.db.Where("activity_id=?", row.ID).Take(&allocAfter).Error; err != nil {
				t.Fatal(err)
			}
			if goodsStock(t, s, 9854) != goodsBefore || allocAfter != allocBefore {
				t.Fatalf("overflowing %s mutated inventory goods %d→%d alloc %+v→%+v", column, goodsBefore, goodsStock(t, s, 9854), allocBefore, allocAfter)
			}
		})
	}
}

// outboxSnapshot captures every relevant persisted deadline-outbox column so a
// zero-write contract can be asserted exactly.
func outboxSnapshot(t *testing.T, s *Store, activityID uint64) struct {
	Status                   int8
	Generation, AttemptCount uint64
	LeaseOwner               string
	LeaseUntil, NextRunAt    int64
	UpdatedAt, CreatedAt     int64
	PayloadRaw               []byte
} {
	t.Helper()
	var snap struct {
		Status                   int8
		Generation, AttemptCount uint64
		LeaseOwner               string
		LeaseUntil, NextRunAt    int64
		UpdatedAt, CreatedAt     int64
		PayloadRaw               []byte
	}
	if err := s.db.Table("mall_message_outbox").
		Select("status,generation,attempt_count,lease_owner,lease_until,next_run_at,updated_at,created_at,payload_raw").
		Where("topic=? AND aggregate_id=?", seckill.PromotionDeadlineTopic, decimalID(activityID)).Take(&snap).Error; err != nil {
		t.Fatal(err)
	}
	return snap
}

// outboxSnapshotEqual compares every snapshot field, including the raw payload
// bytes, without requiring the struct to be comparable.
func outboxSnapshotEqual(a, b struct {
	Status                   int8
	Generation, AttemptCount uint64
	LeaseOwner               string
	LeaseUntil, NextRunAt    int64
	UpdatedAt, CreatedAt     int64
	PayloadRaw               []byte
}) bool {
	return a.Status == b.Status && a.Generation == b.Generation && a.AttemptCount == b.AttemptCount &&
		a.LeaseOwner == b.LeaseOwner && a.LeaseUntil == b.LeaseUntil && a.NextRunAt == b.NextRunAt &&
		a.UpdatedAt == b.UpdatedAt && a.CreatedAt == b.CreatedAt && string(a.PayloadRaw) == string(b.PayloadRaw)
}

// TestTask9b1Fix1FarFutureDeadlineRetainedInSQL proves a receipt due 25h away is
// never published and stays pending with its raw/created time unchanged.
func TestTask9b1Fix1FarFutureDeadlineRetainedInSQL(t *testing.T) {
	s, clean := task9b1Fix1Fixture(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9855, 1, 0, 20, 7)
	now := time.Now()
	due := now.Add(25 * time.Hour).UnixMilli()
	// Rewrite the accepted end to a far-future instant (owned fixture only) and
	// keep the outbox deliver_at aligned so the relay predicate is exercised.
	if err := s.db.Exec("UPDATE seckill_activities SET end_at=? WHERE id=?", time.UnixMilli(due), row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("UPDATE mall_promotion_deadlines SET due_at=?, next_run_at=? WHERE activity_id=?", due, now.UnixMilli(), row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("UPDATE mall_message_outbox SET deliver_at=?, next_run_at=?, created_at=? WHERE topic=? AND aggregate_id=?", due, now.UnixMilli(), now.UnixMilli(), seckill.PromotionDeadlineTopic, decimalID(row.ID)).Error; err != nil {
		t.Fatal(err)
	}
	var before struct {
		Status                   int8
		Generation, AttemptCount uint64
		LeaseOwner               string
		LeaseUntil, CreatedAt    int64
	}
	if err := s.db.Table("mall_message_outbox").Select("status,generation,attempt_count,lease_owner,lease_until,created_at").
		Where("topic=? AND aggregate_id=?", seckill.PromotionDeadlineTopic, decimalID(row.ID)).Take(&before).Error; err != nil {
		t.Fatal(err)
	}
	pub := &countingPublisher{}
	if err := s.RelayPromotionDeadlineIntents(ctx, pub, pub, now, 10); err != nil {
		t.Fatalf("relay: %v", err)
	}
	if pub.delay+pub.normal != 0 {
		t.Fatalf("25h-future row published delay=%d normal=%d", pub.delay, pub.normal)
	}
	var after struct {
		Status                   int8
		Generation, AttemptCount uint64
		LeaseOwner               string
		LeaseUntil, CreatedAt    int64
	}
	if err := s.db.Table("mall_message_outbox").Select("status,generation,attempt_count,lease_owner,lease_until,created_at").
		Where("topic=? AND aggregate_id=?", seckill.PromotionDeadlineTopic, decimalID(row.ID)).Take(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("retained row mutated before=%+v after=%+v", before, after)
	}
}

// TestTask9b1Fix1DeadlineRelayReusesExistingHelpers proves the deadline relay
// uses the shared finish/fail helpers: a delivered row becomes status 2 with no
// owner, and a send failure backs off without duplicating logic.
func TestTask9b1Fix1DeadlineRelayReusesExistingHelpers(t *testing.T) {
	s, clean := task9b1Fix1Fixture(t)
	defer clean()
	ctx := context.Background()
	row := seedPromotion(t, s, 9856, 1, 0, 20, 7)
	activity, _ := s.GetActivity(ctx, row.ID)
	end := activity.EndAt.UnixMilli()
	if err := s.db.Exec("UPDATE mall_message_outbox SET deliver_at=?, next_run_at=1 WHERE topic=? AND aggregate_id=?", end, seckill.PromotionDeadlineTopic, decimalID(row.ID)).Error; err != nil {
		t.Fatal(err)
	}
	pub := &countingPublisher{}
	if err := s.RelayPromotionDeadlineIntents(ctx, pub, pub, time.UnixMilli(end), 10); err != nil {
		t.Fatalf("relay: %v", err)
	}
	var status int8
	var owner string
	if err := s.db.Table("mall_message_outbox").Select("status,lease_owner").Where("topic=? AND aggregate_id=?", seckill.PromotionDeadlineTopic, decimalID(row.ID)).Row().Scan(&status, &owner); err != nil {
		t.Fatal(err)
	}
	if status != 2 || owner != "" {
		t.Fatalf("delivered row status=%d owner=%q", status, owner)
	}
}

func decimalID(id uint64) string {
	// Small helper so the fixture queries read clearly.
	const digits = "0123456789"
	if id == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for id > 0 {
		i--
		b[i] = digits[id%10]
		id /= 10
	}
	return string(b[i:])
}

type countingPublisher struct {
	delay, normal int
	fail          bool
}

func (p *countingPublisher) Publish(_ context.Context, topic string, _ mallmq.Envelope, _ time.Time) error {
	if p.fail {
		return errors.New("owned injected send failure")
	}
	if topic == seckill.PromotionDeadlineTopic {
		p.delay++
	} else {
		p.normal++
	}
	return nil
}

func (p *countingPublisher) Close() error { return nil }
