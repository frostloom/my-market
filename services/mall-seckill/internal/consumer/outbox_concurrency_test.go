package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func siblingStore(t *testing.T, s *store.Store) *store.Store {
	t.Helper()
	d := s.DB().Dialector.(*gormmysql.Dialector)
	other, err := store.OpenStore(d.Config.DSN)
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

type serialOrders struct {
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
	err     error
}

func (o *serialOrders) CreateSeckillOrder(ctx context.Context, r *mallv1.CreateSeckillOrderReq, _ ...grpc.CallOption) (*mallv1.OrderReply, error) {
	o.calls.Add(1)
	if o.entered != nil {
		close(o.entered)
	}
	if o.release != nil {
		select {
		case <-o.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &mallv1.OrderReply{OrderNo: r.Voucher}, o.err
}
func (*serialOrders) GetSeckillOrderState(context.Context, *mallv1.GetSeckillOrderStateReq, ...grpc.CallOption) (*mallv1.SeckillOrderStateReply, error) {
	panic("unused")
}
func (*serialOrders) ExpireSeckillOrder(context.Context, *mallv1.ExpireSeckillOrderReq, ...grpc.CallOption) (*mallv1.ExpireSeckillOrderReply, error) {
	panic("unused")
}

func fix1SeedPolicyIntent(t *testing.T, s *store.Store, id uint64, seq int, policy uint32, due time.Time) store.OutboxRow {
	t.Helper()
	ev := event(id, '1')
	ev.Voucher = fmt.Sprintf("M20261127120000%06d", seq)
	ev.TenantID = uint64(920000 + seq)
	if policy == 2 {
		ev.EventID = "seckill.reservation:" + ev.Voucher
		ev.TransportVersion = 2
		ev.PolicyVersion = 2
		ev.OrdinaryPriceCent = 200
		ev.DiscountDeadlineMs = ev.CreatedAtMs + 60000
		ev.AllocationID = 1
		ev.PromotionVersion = 1
	}
	b, _ := json.Marshal(ev)
	if err := s.DB().Exec("INSERT INTO seckill_outbox(voucher_no,kind,payload,next_run_at,retry_count) VALUES(?,1,?,?,4)", ev.Voucher, string(b), due).Error; err != nil {
		t.Fatal(err)
	}
	var row store.OutboxRow
	if err := s.DB().Where("voucher_no=?", ev.Voucher).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}
func fix1CheckDeferred(t *testing.T, s *store.Store, before store.OutboxRow, due time.Time) {
	t.Helper()
	var row store.OutboxRow
	if err := s.DB().First(&row, before.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != 1 || row.RetryCount != before.RetryCount || string(row.Payload) != string(before.Payload) || !row.NextRunAt.Equal(due) {
		t.Fatalf("deferral changed immutable/pending state: row=%+v wantdue=%v", row, due)
	}
	var last string
	if err := s.DB().Raw("SELECT last_error FROM seckill_outbox WHERE id=?", row.ID).Scan(&last).Error; err != nil || !strings.Contains(last, "policy2 not ready") {
		t.Fatal("notready cause not durable/visible", last, err)
	}
}
func TestTask3Fix1PolicyDeferralMakesLegacyPagesFair(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	id := storetest.SeedActivity(t, s, 200, 0)
	blocked := make([]store.OutboxRow, 0, 101)
	for i := 1; i <= 101; i++ {
		blocked = append(blocked, fix1SeedPolicyIntent(t, s, id, i, 2, now))
	}
	legacy := fix1SeedPolicyIntent(t, s, id, 102, 0, now)
	calls := []string{}
	orders := &storetest.FakeOrderState{CreateFn: func(_ context.Context, r *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
		calls = append(calls, r.Voucher)
		return &mallv1.OrderReply{OrderNo: r.Voucher}, nil
	}}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	for round := 0; round < 2; round++ {
		if err := h.ProcessOutbox(ctx, orders, now); !errors.Is(err, seckill.ErrPolicyNotReady) {
			t.Fatal("notready error hidden", err)
		}
	}
	if len(calls) != 1 || calls[0] != legacy.VoucherNo {
		t.Fatal("101 blocked intents starved higher-id legacy", calls)
	}
	for _, row := range blocked {
		fix1CheckDeferred(t, s, row, now.Add(30*time.Second))
	}
	// Repeat beyond retry limit. Older due rows win even when lower policy2 IDs
	// become due again at 30s; policy2 still never enters old authority creation.
	for round := 1; round <= 6; round++ {
		at := now.Add(time.Duration(round) * 30 * time.Second)
		next := fix1SeedPolicyIntent(t, s, id, 102+round, 0, at.Add(-time.Millisecond))
		for pass := 0; pass < 2; pass++ {
			if err := h.ProcessOutbox(ctx, orders, at); !errors.Is(err, seckill.ErrPolicyNotReady) {
				t.Fatal(err)
			}
		}
		if len(calls) != round+1 || calls[round] != next.VoucherNo {
			t.Fatal("repeated due policy2 starved older-due legacy", round, calls)
		}
		for _, row := range blocked {
			fix1CheckDeferred(t, s, row, at.Add(30*time.Second))
		}
	}
}

func TestTask3Fix1PolicyDeferralSQLFailureRollsBack(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)
	id := storetest.SeedActivity(t, s, 1, 0)
	before := fix1SeedPolicyIntent(t, s, id, 1, 2, now)
	if err := s.DB().Exec("CREATE TRIGGER fix1_defer_fail BEFORE UPDATE ON seckill_outbox FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='owned defer failure'").Error; err != nil {
		t.Fatal(err)
	}
	calls := 0
	orders := &storetest.FakeOrderState{CreateFn: func(context.Context, *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
		calls++
		return nil, nil
	}}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	err := h.ProcessOutbox(ctx, orders, now)
	if !errors.Is(err, seckill.ErrPolicyNotReady) || !strings.Contains(err.Error(), "owned defer failure") {
		t.Fatal("defer SQL failure hidden", err)
	}
	var row store.OutboxRow
	s.DB().First(&row, before.ID)
	var last string
	s.DB().Raw("SELECT last_error FROM seckill_outbox WHERE id=?", before.ID).Scan(&last)
	if row.Status != 1 || row.RetryCount != 4 || string(row.Payload) != string(before.Payload) || !row.NextRunAt.Equal(before.NextRunAt) || last != "" || calls != 0 {
		t.Fatal("failed defer mutated/RPC", row, last, calls)
	}
	if err := s.DB().Exec("DROP TRIGGER fix1_defer_fail").Error; err != nil {
		t.Fatal(err)
	}
	if err := h.ProcessOutbox(ctx, orders, now); !errors.Is(err, seckill.ErrPolicyNotReady) {
		t.Fatal(err)
	}
	fix1CheckDeferred(t, s, before, now.Add(30*time.Second))
}

func TestTask3Fix1PolicyDeferralUsesFreshExecution(t *testing.T) {
	for _, kind := range []string{"future", "done", "failed", "fresh_policy2"} {
		t.Run(kind, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			now := time.Now().Truncate(time.Millisecond)
			id := storetest.SeedActivity(t, s, 1, 0)
			policy := uint32(2)
			if kind == "fresh_policy2" {
				policy = 0
			}
			before := fix1SeedPolicyIntent(t, s, id, 1, policy, now)
			other := siblingStore(t, s)
			var once sync.Once
			if err := s.DB().Callback().Query().After("gorm:query").Register("fix1:after-pull", func(tx *gorm.DB) {
				if tx.Statement.Table == "seckill_outbox" {
					once.Do(func() {
						var err error
						switch kind {
						case "future":
							err = other.DB().Exec("UPDATE seckill_outbox SET next_run_at=? WHERE id=?", now.Add(time.Hour), before.ID).Error
						case "done":
							err = other.DB().Exec("UPDATE seckill_outbox SET status=2 WHERE id=?", before.ID).Error
						case "failed":
							err = other.DB().Exec("UPDATE seckill_outbox SET status=3 WHERE id=?", before.ID).Error
						case "fresh_policy2":
							ev := event(id, '1')
							ev.EventID = "seckill.reservation:" + ev.Voucher
							ev.TransportVersion = 2
							ev.PolicyVersion = 2
							ev.OrdinaryPriceCent = 200
							ev.DiscountDeadlineMs = ev.CreatedAtMs + 60000
							ev.AllocationID = 1
							ev.PromotionVersion = 1
							b, _ := json.Marshal(ev)
							err = other.DB().Exec("UPDATE seckill_outbox SET payload=? WHERE id=?", string(b), before.ID).Error
						}
						if err != nil {
							t.Error(err)
						}
					})
				}
			}); err != nil {
				t.Fatal(err)
			}
			calls := 0
			orders := &storetest.FakeOrderState{CreateFn: func(context.Context, *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
				calls++
				return nil, nil
			}}
			err := consumer.NewHandler(s, rdb, logger(io.Discard)).ProcessOutbox(ctx, orders, now)
			s.DB().Callback().Query().Remove("fix1:after-pull")
			if kind == "fresh_policy2" {
				if !errors.Is(err, seckill.ErrPolicyNotReady) {
					t.Fatal(err)
				}
				var fresh store.OutboxRow
				s.DB().First(&fresh, before.ID)
				if fresh.Status != 1 || fresh.RetryCount != 4 || !fresh.NextRunAt.Equal(now.Add(30*time.Second)) {
					t.Fatal("fresh policy not deferred", fresh)
				}
			} else if err != nil {
				t.Fatal("stale row executed", err)
			} else {
				var after store.OutboxRow
				if err := s.DB().First(&after, before.ID).Error; err != nil {
					t.Fatal(err)
				}
				var last string
				s.DB().Raw("SELECT last_error FROM seckill_outbox WHERE id=?", before.ID).Scan(&last)
				wantedStatus := int8(1)
				wantedDue := now.Add(time.Hour)
				if kind == "done" {
					wantedStatus = 2
					wantedDue = now
				}
				if kind == "failed" {
					wantedStatus = 3
					wantedDue = now
				}
				if after.Status != wantedStatus || !after.NextRunAt.Equal(wantedDue) || after.RetryCount != before.RetryCount || string(after.Payload) != string(before.Payload) || last != "" {
					t.Fatal("stale candidate changed fresh durable state", after, last)
				}
			}
			if calls != 0 {
				t.Fatal("stale/blocked policy called legacy", calls)
			}
		})
	}
}

func TestOutboxConcurrentSuccessSerializesFifthFailure(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	other := siblingStore(t, s)
	ev := event(storetest.SeedActivity(t, s, 1, 0), '1')
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_outbox SET retry_count=4").Error; err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	a := &serialOrders{entered: entered, release: release}
	b := &serialOrders{err: errors.New("fifth failure")}
	doneA, doneB := make(chan error, 1), make(chan error, 1)
	go func() {
		doneA <- consumer.NewHandler(s, rdb, logger(io.Discard)).ProcessOutbox(ctx, a, time.Now().Add(time.Hour))
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first executor did not start")
	}
	pulled := make(chan struct{})
	var pullOnce sync.Once
	other.DB().Callback().Query().After("gorm:query").Register("test:second-pull", func(tx *gorm.DB) {
		if tx.Statement.Table == "seckill_outbox" {
			pullOnce.Do(func() { close(pulled) })
		}
	})
	defer other.DB().Callback().Query().Remove("test:second-pull")
	go func() {
		doneB <- consumer.NewHandler(other, rdb, logger(io.Discard)).ProcessOutbox(ctx, b, time.Now().Add(time.Hour))
	}()
	select {
	case <-pulled:
	case <-ctx.Done():
		t.Fatal("second executor did not pull")
	}
	// The second executor has already selected the same candidate. It must wait
	// for exclusive execution, not invoke its remote action on this stale row.
	select {
	case err := <-doneB:
		t.Errorf("second executor ran before release: %v", err)
	case <-time.After(60 * time.Millisecond):
	}
	if b.calls.Load() != 0 {
		t.Error("concurrent fifth failure reached authority")
	}
	once.Do(func() { close(release) })
	select {
	case err := <-doneA:
		if err != nil {
			t.Error(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// A RED run may have consumed doneB above; only wait when it never executed.
	if b.calls.Load() == 0 {
		select {
		case err := <-doneB:
			if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	row := outbox(t, s)
	if row.Status != 2 || row.RetryCount != 4 || a.calls.Load() != 1 || b.calls.Load() != 0 {
		t.Fatalf("row=%+v action calls=%d/%d", row, a.calls.Load(), b.calls.Load())
	}
}

func TestOutboxFifthFailureSerializesBeforeAnyLaterAction(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	other := siblingStore(t, s)
	ctx := context.Background()
	ev := event(storetest.SeedActivity(t, s, 1, 0), '1')
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("UPDATE seckill_outbox SET retry_count=4").Error; err != nil {
		t.Fatal(err)
	}
	failure := &serialOrders{err: errors.New("fifth failure")}
	if err := consumer.NewHandler(s, rdb, logger(io.Discard)).ProcessOutbox(ctx, failure, time.Now().Add(time.Hour)); err == nil {
		t.Fatal("failure hidden")
	}
	success := &serialOrders{}
	if err := consumer.NewHandler(other, rdb, logger(io.Discard)).ProcessOutbox(ctx, success, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if success.calls.Load() != 0 || outbox(t, s).Status != 3 {
		t.Fatal("terminal failure performed unrecorded later action")
	}
}

func TestOutboxSuccessfulActionReplaysAfterDoneSQLRollback(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	ev := event(storetest.SeedActivity(t, s, 1, 0), '1')
	if _, err := s.PersistOrder(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Exec("CREATE TRIGGER outbox_done_fail BEFORE UPDATE ON seckill_outbox FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='owned injected failure'").Error; err != nil {
		t.Fatal(err)
	}
	success := &serialOrders{}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	if err := h.ProcessOutbox(ctx, success, time.Now().Add(time.Hour)); err == nil {
		t.Fatal("done SQL failure hidden")
	}
	if row := outbox(t, s); row.Status != 1 || row.RetryCount != 0 || success.calls.Load() != 1 {
		t.Fatal("failed done must leave replayable intent", row)
	}
	if err := s.DB().Exec("DROP TRIGGER outbox_done_fail").Error; err != nil {
		t.Fatal(err)
	}
	if err := h.ProcessOutbox(ctx, success, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if row := outbox(t, s); row.Status != 2 || row.RetryCount != 0 || success.calls.Load() != 2 {
		t.Fatal("idempotent action replay did not converge", row)
	}
}

type applyGateHook struct {
	entered, release chan struct{}
	calls            atomic.Int32
}

func (h *applyGateHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *applyGateHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *applyGateHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "evalsha" && h.calls.Add(1) == 1 {
			close(h.entered)
			select {
			case <-h.release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return next(ctx, cmd)
	}
}
func TestRecoveryOutboxConcurrentApplyRunsOnce(t *testing.T) {
	for _, kind := range []string{"restock", "compensate"} {
		t.Run(kind, func(t *testing.T) {
			var s *store.Store
			var rdb *redis.Client
			var ev seckill.OrderEvent
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if kind == "restock" {
				s, rdb, _ = storetest.New(t)
				ev = event(storetest.SeedWarmActivity(t, s, rdb, 1), '1')
				ev.CreatedAtMs = time.Now().Add(-16 * time.Minute).UnixMilli()
				if _, err := s.PersistOrder(ctx, ev); err != nil {
					t.Fatal(err)
				}
				if _, err := s.CloseTimedOutSeckill(ctx, &storetest.FakeOrderState{}, time.Now(), 100); err != nil {
					t.Fatal(err)
				}
				if err := rdb.Set(ctx, seckill.StockKey(ev.ActivityID), 0, 0).Err(); err != nil {
					t.Fatal(err)
				}
			} else {
				var id uint64
				s, rdb, id, ev = buyerConflictFixture(t)
				if _, err := s.ResolveConflict(ctx, rdb, id, ev.Voucher, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			k := store.OutboxRestock
			if kind == "compensate" {
				k = store.OutboxCompensate
			}
			if err := s.DB().Exec("UPDATE seckill_outbox SET retry_count=4 WHERE kind=?", k).Error; err != nil {
				t.Fatal(err)
			}
			other := siblingStore(t, s)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			gate := &applyGateHook{entered: entered, release: release}
			rdb.AddHook(gate)
			pass := func(st *store.Store) error {
				h := consumer.NewHandler(st, rdb, logger(io.Discard))
				if kind == "restock" {
					return h.ProcessRestock(ctx, time.Now().Add(time.Hour))
				}
				return h.ProcessCompensate(ctx, time.Now().Add(time.Hour))
			}
			da, db := make(chan error, 1), make(chan error, 1)
			go func() { da <- pass(s) }()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			pulled := make(chan struct{})
			var pullOnce sync.Once
			other.DB().Callback().Query().After("gorm:query").Register("test:second-recovery-pull", func(tx *gorm.DB) {
				if tx.Statement.Table == "seckill_outbox" {
					pullOnce.Do(func() { close(pulled) })
				}
			})
			defer other.DB().Callback().Query().Remove("test:second-recovery-pull")
			go func() { db <- pass(other) }()
			select {
			case <-pulled:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			completed := false
			select {
			case err := <-db:
				completed = true
				t.Errorf("second apply ran before release: %v", err)
			case <-time.After(60 * time.Millisecond):
			}
			if gate.calls.Load() != 1 {
				t.Error("second Redis apply ran while first was pending")
			}
			once.Do(func() { close(release) })
			select {
			case err := <-da:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if !completed {
				select {
				case err := <-db:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			var row store.OutboxRow
			if err := s.DB().Where("kind=?", k).First(&row).Error; err != nil {
				t.Fatal(err)
			}
			if row.Status != 2 || row.RetryCount != 4 || gate.calls.Load() != 1 {
				t.Fatalf("row=%+v applies=%d", row, gate.calls.Load())
			}
		})
	}
}
