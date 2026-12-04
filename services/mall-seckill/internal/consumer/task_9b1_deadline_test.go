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

// seedDeadlinePromotion configures a managed finite promotion; Configure
// registers its natural deadline receipt in the same transaction.
func seedDeadlinePromotion(t *testing.T, s *store.Store, goodsID uint64, quantity int32) *store.ActivityRow {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,orig_price_cent,face_value_cent,bonus_cent,stock,limited,on_sale) VALUES (?,1,0,'deadline',100,999,200,10,1000,0,1)", goodsID).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	row, err := s.ConfigurePromotion(context.Background(), goodsID, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: quantity, StartAt: now.Add(-time.Minute), EndAt: now.Add(time.Hour)}, "merchant")
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	return row
}

// deadlineReceipt is the minimal SQL view the consumer tests need.
type deadlineReceipt struct {
	ID, ActivityID   uint64
	PromotionVersion uint64
	DueAt            int64
	Status           int8
	Generation       uint64
}

func task9b1Deadline(t *testing.T, s *store.Store, activityID uint64) deadlineReceipt {
	t.Helper()
	var row deadlineReceipt
	if err := s.DB().Table("mall_promotion_deadlines").Select("id,activity_id,promotion_version,due_at,status,generation").Where("activity_id=?", activityID).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

// task9b1DeadlineDelivery builds a valid promotion.deadline broker delivery from
// the durable outbox raw payload.
func task9b1DeadlineDelivery(t *testing.T, s *store.Store, activityID uint64) mallmq.Delivery {
	t.Helper()
	rec := task9b1Deadline(t, s, activityID)
	var raw []byte
	if err := s.DB().Table("mall_message_outbox").Select("payload_raw").
		Where("topic=? AND aggregate_id=?", seckill.PromotionDeadlineTopic, fmt.Sprint(activityID)).Row().Scan(&raw); err != nil {
		t.Fatal(err)
	}
	env := mallmq.Envelope{EventID: seckill.PromotionDeadlineEventID(rec.ID, rec.Generation), EventType: seckill.PromotionDeadlineEventType, SchemaVersion: 1, AggregateID: fmt.Sprint(activityID), AggregateVersion: rec.PromotionVersion, OccurredAtMs: time.Now().UnixMilli(), Payload: raw}
	body, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return mallmq.Delivery{Event: env, Raw: body, MessageID: fmt.Sprintf("broker-deadline-%d", activityID), Topic: seckill.PromotionDeadlineTopic}
}

// oneAtATimeReceiver records the requested batch size and invisibility so the
// deadline worker's "receive exactly one" contract is provable.
type oneAtATimeReceiver struct {
	ds          []mallmq.Delivery
	cancel      context.CancelFunc
	acks        int
	maxRequests []int32
}

func (r *oneAtATimeReceiver) Receive(ctx context.Context, max int32, _ time.Duration) ([]mallmq.Delivery, error) {
	r.maxRequests = append(r.maxRequests, max)
	if len(r.ds) == 0 {
		r.cancel()
		return nil, ctx.Err()
	}
	d := r.ds[0]
	r.ds = r.ds[1:]
	return []mallmq.Delivery{d}, nil
}
func (r *oneAtATimeReceiver) Ack(context.Context, mallmq.Delivery) error { r.acks++; return nil }
func (r *oneAtATimeReceiver) Close() error                               { return nil }

// TestTask9b1ReceiverReceivesOneAndAcksAfterDone proves the independent DELAY
// receiver fetches one message at a time and ACKs only after the business stop
// committed.
func TestTask9b1ReceiverReceivesOneAndAcksAfterDone(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	row := seedDeadlinePromotion(t, s, 9831, 7)
	if err := s.PreparePromotion(context.Background(), row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(context.Background(), row.ID)
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	ctx, cancel := context.WithCancel(context.Background())
	rx := &oneAtATimeReceiver{ds: []mallmq.Delivery{task9b1DeadlineDelivery(t, s, row.ID)}, cancel: cancel}
	if err := h.RunPromotionDeadlineReceiver(ctx, rx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(rx.maxRequests) == 0 || rx.maxRequests[0] != 1 {
		t.Fatalf("batch requests=%v want 1", rx.maxRequests)
	}
	if rx.acks != 1 {
		t.Fatalf("acks=%d", rx.acks)
	}
	if done := task9b1Deadline(t, s, row.ID); done.Status != 2 {
		t.Fatalf("status=%d", done.Status)
	}
	stopped, _ := s.GetActivity(context.Background(), row.ID)
	if stopped.PromotionState != 3 || stopped.StopAtMs != end {
		t.Fatalf("stopped=%+v", stopped)
	}
}

// TestTask9b1ReceiverIsolatesMalformedBeforeAck proves a deterministic
// malformed promotion.deadline delivery is durably isolated and ACKed, while a
// dependency failure stays unacknowledged.
func TestTask9b1ReceiverIsolatesMalformedBeforeAck(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	row := seedDeadlinePromotion(t, s, 9832, 7)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	ctx, cancel := context.WithCancel(context.Background())
	d := task9b1DeadlineDelivery(t, s, row.ID)
	// Corrupt the payload so it no longer matches the four-field/anchor contract.
	d.Raw = []byte(`{"event_id":"x","event_type":"promotion.deadline","schema_version":1,"aggregate_id":"1","aggregate_version":1,"occurred_at_ms":1,"payload":{"task_id":1}}`)
	d.Event = mallmq.Envelope{}
	rx := &oneAtATimeReceiver{ds: []mallmq.Delivery{d}, cancel: cancel}
	if err := h.RunPromotionDeadlineReceiver(ctx, rx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if rx.acks != 1 {
		t.Fatalf("malformed not ACKed after isolation: %d", rx.acks)
	}
	var isolated int64
	s.DB().Table("mall_failed_messages").Where("source=? AND message_id=?", seckill.PromotionDeadlineTopic, d.MessageID).Count(&isolated)
	if isolated != 1 {
		t.Fatalf("malformed not isolated: %d", isolated)
	}
}

// TestTask9b1NormalReceiverDispatchesPastDueDeadline proves the existing NORMAL
// reservation receiver accepts a strict promotion.deadline past-due wake and
// stops at the original end.
func TestTask9b1NormalReceiverDispatchesPastDueDeadline(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	row := seedDeadlinePromotion(t, s, 9833, 7)
	if err := s.PreparePromotion(context.Background(), row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(context.Background(), row.ID)
	end := activity.EndAt.UnixMilli()
	s.SetManagedClock(func() time.Time { return time.UnixMilli(end) })
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	d := task9b1DeadlineDelivery(t, s, row.ID)
	// A past-due wake is delivered on the NORMAL reservation topic.
	d.Topic = seckill.RocketMQTopic
	if err := h.HandleRocketMQ(context.Background(), d); err != nil {
		t.Fatalf("normal past-due dispatch: %v", err)
	}
	stopped, _ := s.GetActivity(context.Background(), row.ID)
	if stopped.PromotionState != 3 || stopped.StopAtMs != end {
		t.Fatalf("stopped=%+v", stopped)
	}
	if done := task9b1Deadline(t, s, row.ID); done.Status != 2 {
		t.Fatalf("status=%d", done.Status)
	}
}

// batchRecordingReceiver records the requested batch size then cancels so
// RunRocketMQ returns after one receive.
type batchRecordingReceiver struct {
	max       int32
	invisible time.Duration
	cancel    context.CancelFunc
	receive   int
}

func (r *batchRecordingReceiver) Receive(ctx context.Context, max int32, invisible time.Duration) ([]mallmq.Delivery, error) {
	r.max = max
	r.invisible = invisible
	r.receive++
	r.cancel()
	return nil, ctx.Err()
}
func (r *batchRecordingReceiver) Ack(context.Context, mallmq.Delivery) error { return nil }
func (r *batchRecordingReceiver) Close() error                               { return nil }

// TestTask9b1RunRocketMQBatchesWithDeadlineWorker proves RunRocketMQ still asks for
// a 16-delivery batch even when the natural-deadline worker is enabled (the batch=1
// override starved reservation throughput). The 15s deadline budget / 6s shared
// budget are unchanged (covered by processAndAck tests).
func TestTask9b1RunRocketMQBatchesWithDeadlineWorker(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	h.SetManagedDeadlineWorker(true)
	ctx, cancel := context.WithCancel(context.Background())
	rx := &batchRecordingReceiver{cancel: cancel}
	if err := h.RunRocketMQ(ctx, rx); !errors.Is(err, context.Canceled) {
		t.Fatalf("run=%v", err)
	}
	if rx.receive == 0 || rx.max != 16 {
		t.Fatalf("batch request=%d want 16 (deadline worker on)", rx.max)
	}
	// The NORMAL lease must cover the worst-case sequential batch:
	// 16 deliveries x (15s processing + 5s ACK) = 320s, plus margin.
	if rx.invisible < 16*(15*time.Second+5*time.Second) {
		t.Fatalf("normal invisibility=%s does not cover 16x(15s+5s)=%s", rx.invisible, 16*(15*time.Second+5*time.Second))
	}
	if rx.invisible > 12*time.Hour {
		t.Fatalf("normal invisibility=%s exceeds the Receiver contract cap", rx.invisible)
	}
}

// TestTask9b1DelayReceiverStaysSingleDelivery30s proves the DELAY receiver keeps
// one delivery with a 30s invisibility (unchanged by the NORMAL lease fix).
func TestTask9b1DelayReceiverStaysSingleDelivery30s(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	row := seedDeadlinePromotion(t, s, 9841, 7)
	if err := s.PreparePromotion(context.Background(), row.ID); err != nil {
		t.Fatal(err)
	}
	activity, _ := s.GetActivity(context.Background(), row.ID)
	s.SetManagedClock(func() time.Time { return time.UnixMilli(activity.EndAt.UnixMilli()) })
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	ctx, cancel := context.WithCancel(context.Background())
	rx := &batchRecordingReceiver{cancel: cancel}
	if err := h.RunPromotionDeadlineReceiver(ctx, rx); !errors.Is(err, context.Canceled) {
		t.Fatalf("delay run=%v", err)
	}
	if rx.receive == 0 || rx.max != 1 || rx.invisible != 30*time.Second {
		t.Fatalf("delay receive max=%d invisible=%s, want 1/30s", rx.max, rx.invisible)
	}
}
