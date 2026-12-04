package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
)

// deadlineBudgetReceiver records the ACK context deadline seen by Ack, so a test
// can prove the ACK uses its own fresh ~5s budget rather than the 15s processing
// context (which is cancelled before ACK).
type deadlineBudgetReceiver struct {
	ds          []mallmq.Delivery
	cancel      context.CancelFunc
	acks        int
	ackDeadline time.Duration
	ackCanceled bool
}

func (r *deadlineBudgetReceiver) Receive(ctx context.Context, _ int32, _ time.Duration) ([]mallmq.Delivery, error) {
	if len(r.ds) == 0 {
		r.cancel()
		return nil, ctx.Err()
	}
	d := r.ds[0]
	r.ds = r.ds[1:]
	return []mallmq.Delivery{d}, nil
}
func (r *deadlineBudgetReceiver) Ack(ctx context.Context, _ mallmq.Delivery) error {
	r.acks++
	r.ackCanceled = ctx.Err() != nil
	if deadline, ok := ctx.Deadline(); ok {
		r.ackDeadline = time.Until(deadline)
	}
	return nil
}
func (r *deadlineBudgetReceiver) Close() error { return nil }

// TestTask9b1Fix1ReceiverAckUsesFreshFiveSecondBudget proves the DELAY receiver
// ACKs with a fresh ~5s context that is not the (already cancelled) 15s process
// context.
func TestTask9b1Fix1ReceiverAckUsesFreshFiveSecondBudget(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	row := seedDeadlinePromotion(t, s, 9861, 7)
	if err := s.PreparePromotion(context.Background(), row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(context.Background(), row.ID)
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	ctx, cancel := context.WithCancel(context.Background())
	rx := &deadlineBudgetReceiver{ds: []mallmq.Delivery{task9b1DeadlineDelivery(t, s, row.ID)}, cancel: cancel}
	if err := h.RunPromotionDeadlineReceiver(ctx, rx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if rx.acks != 1 {
		t.Fatalf("acks=%d", rx.acks)
	}
	if rx.ackCanceled {
		t.Fatal("ACK received an already-cancelled context")
	}
	if rx.ackDeadline <= 0 || rx.ackDeadline > 5*time.Second || rx.ackDeadline < 4*time.Second {
		t.Fatalf("ACK budget=%v want ~5s (not the 15s process context)", rx.ackDeadline)
	}
}

// TestTask9b1Fix1ReceiverDependencyErrorStaysUnacked proves a dependency error
// (missing managed Redis) yields ACK0 and no durable isolated message, for both
// the DELAY and the NORMAL past-due path.
func TestTask9b1Fix1ReceiverDependencyErrorStaysUnacked(t *testing.T) {
	for _, path := range []string{"delay", "normal"} {
		t.Run(path, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			// No promotion Redis injected: the process fails closed as a dependency
			// error and must remain unacknowledged (never durably failed).
			row := seedDeadlinePromotion(t, s, 9862, 7)
			h := consumer.NewHandler(s, rdb, logger(io.Discard))
			ctx, cancel := context.WithCancel(context.Background())
			d := task9b1DeadlineDelivery(t, s, row.ID)
			if path == "normal" {
				d.Topic = seckill.RocketMQTopic
				rx := &deadlineBudgetReceiver{ds: []mallmq.Delivery{d}, cancel: cancel}
				if err := h.RunRocketMQ(ctx, rx); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				if rx.acks != 0 {
					t.Fatalf("normal dependency error ACKed: %d", rx.acks)
				}
			} else {
				rx := &deadlineBudgetReceiver{ds: []mallmq.Delivery{d}, cancel: cancel}
				if err := h.RunPromotionDeadlineReceiver(ctx, rx); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				if rx.acks != 0 {
					t.Fatalf("delay dependency error ACKed: %d", rx.acks)
				}
			}
			var isolated int64
			s.DB().Table("mall_failed_messages").Where("source IN ?", []string{seckill.PromotionDeadlineTopic, seckill.RocketMQTopic}).Count(&isolated)
			if isolated != 0 {
				t.Fatalf("dependency error durably isolated: %d", isolated)
			}
		})
	}
}

// TestTask9b1Fix1DurableFailedEvidence proves a delivered promotion.deadline whose
// SQL task due was corrupted away from the original end is durably failed
// (status=3) with its raw body isolated in mall_failed_messages, and that the
// stock/allocation are unchanged. A stale future delivery cannot fail a healthy
// row.
func TestTask9b1Fix1DurableFailedEvidence(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	row := seedDeadlinePromotion(t, s, 9863, 7)
	if err := s.PreparePromotion(context.Background(), row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(context.Background(), row.ID)
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	var beforeAlloc store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&beforeAlloc).Error; err != nil {
		t.Fatal(err)
	}
	beforeStock := deadlineGoodsStock(t, s, 9863)
	// Corrupt the SQL task due away from the original activity end.
	task := task9b1Deadline(t, s, row.ID)
	if err := s.DB().Exec("UPDATE mall_promotion_deadlines SET due_at=due_at+1000 WHERE id=?", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	d := task9b1DeadlineDelivery(t, s, row.ID)
	if err := h.HandlePromotionDeadlineDelivery(context.Background(), d); err != nil {
		t.Fatalf("malformed due must isolate, not fail: %v", err)
	}
	if done := task9b1Deadline(t, s, row.ID); done.Status != 3 {
		t.Fatalf("durable failed status=%d want 3", done.Status)
	}
	var body []byte
	if err := s.DB().Raw("SELECT body FROM mall_failed_messages WHERE source=? AND message_id=?", seckill.PromotionDeadlineTopic, d.MessageID).Row().Scan(&body); err != nil {
		t.Fatalf("raw not isolated: %v", err)
	}
	if string(body) != string(d.Raw) {
		t.Fatal("isolated body differs from raw")
	}
	var afterAlloc store.AllocationRow
	if err := s.DB().Where("activity_id=?", row.ID).Take(&afterAlloc).Error; err != nil {
		t.Fatal(err)
	}
	if afterAlloc != beforeAlloc || deadlineGoodsStock(t, s, 9863) != beforeStock {
		t.Fatalf("failed evidence mutated inventory: alloc %+v→%+v stock %d→%d", beforeAlloc, afterAlloc, beforeStock, deadlineGoodsStock(t, s, 9863))
	}
	// A stale future delivery referencing a mismatched generation cannot fail a
	// healthy row: it is isolated, and the row stays pending for its real owner.
	fresh := seedDeadlinePromotion(t, s, 9864, 7)
	if err := s.PreparePromotion(context.Background(), fresh.ID); err != nil {
		t.Fatal(err)
	}
	freshTask := task9b1Deadline(t, s, fresh.ID)
	freshEnv := task9b1DeadlineDelivery(t, s, fresh.ID)
	// Rewrite the payload generation to a future value while keeping the event id
	// consistent with the payload, so the row itself is not referenced.
	env := freshEnv.Event
	env.EventID = seckill.PromotionDeadlineEventID(freshTask.ID, freshTask.Generation+9)
	env.Payload = []byte(fmt.Sprintf(`{"task_id":%d,"generation":%d,"activity_id":%d,"promotion_version":%d}`, freshTask.ID, freshTask.Generation+9, fresh.ID, freshTask.PromotionVersion))
	raw, _ := json.Marshal(env)
	stale := mallmq.Delivery{Event: env, Raw: raw, MessageID: "broker-stale-future", Topic: seckill.PromotionDeadlineTopic}
	if err := h.HandlePromotionDeadlineDelivery(context.Background(), stale); err != nil {
		t.Fatalf("stale delivery must isolate, not fail: %v", err)
	}
	if got := task9b1Deadline(t, s, fresh.ID); got.Status != 1 {
		t.Fatalf("stale delivery failed a healthy row: status=%d", got.Status)
	}
}

func deadlineGoodsStock(t *testing.T, s *store.Store, id uint64) int {
	t.Helper()
	var stock int
	if err := s.DB().Table("goods").Select("stock").Where("id=?", id).Scan(&stock).Error; err != nil {
		t.Fatal(err)
	}
	return stock
}

// TestTask9b1Fix1NormalReceiverAckUsesFreshFiveSecondBudget proves a successful
// past-due promotion.deadline delivered on the NORMAL receiver also ACKs with a
// fresh ~5s context (not the 15s process child), distinct from the ordinary
// shared-6s path.
func TestTask9b1Fix1NormalReceiverAckUsesFreshFiveSecondBudget(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	row := seedDeadlinePromotion(t, s, 9865, 7)
	if err := s.PreparePromotion(context.Background(), row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(context.Background(), row.ID)
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	ctx, cancel := context.WithCancel(context.Background())
	d := task9b1DeadlineDelivery(t, s, row.ID)
	d.Topic = seckill.RocketMQTopic
	rx := &deadlineBudgetReceiver{ds: []mallmq.Delivery{d}, cancel: cancel}
	if err := h.RunRocketMQ(ctx, rx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if rx.acks != 1 {
		t.Fatalf("acks=%d", rx.acks)
	}
	if rx.ackCanceled {
		t.Fatal("NORMAL deadline ACK received a cancelled context")
	}
	if rx.ackDeadline <= 0 || rx.ackDeadline > 5*time.Second || rx.ackDeadline < 4*time.Second {
		t.Fatalf("NORMAL deadline ACK budget=%v want ~5s (not 15s process child)", rx.ackDeadline)
	}
	if done := task9b1Deadline(t, s, row.ID); done.Status != 2 {
		t.Fatalf("status=%d", done.Status)
	}
}
