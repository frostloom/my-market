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

// promotionDelivery builds a valid promotion.prepare broker delivery whose raw
// envelope matches the frozen SQL intent of the configured activity.
func promotionDelivery(t *testing.T, s *store.Store, activityID uint64) mallmq.Delivery {
	t.Helper()
	var raw []byte
	if err := s.DB().Table("mall_message_outbox").Select("payload_raw").Where("aggregate_id=? AND event_type=?", fmt.Sprint(activityID), seckill.PromotionPrepareEventType).Row().Scan(&raw); err != nil {
		t.Fatal(err)
	}
	env := mallmq.Envelope{EventID: fmt.Sprintf("promotion.prepare:%d:1", activityID), EventType: seckill.PromotionPrepareEventType, SchemaVersion: 1, AggregateID: fmt.Sprint(activityID), AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(), Payload: raw}
	body, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return mallmq.Delivery{Event: env, Raw: body, MessageID: fmt.Sprintf("broker-promotion-%d", activityID), Topic: seckill.RocketMQTopic}
}

func configurePromotionForTest(t *testing.T, s *store.Store, goodsID uint64) *store.ActivityRow {
	t.Helper()
	if err := s.DB().Exec("INSERT INTO goods (id,type,category_id,name,price_cent,stock,on_sale) VALUES (?,1,0,'promotion',100,20,1)", goodsID).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	row, err := s.ConfigurePromotion(context.Background(), goodsID, 0, store.PromotionConfig{SeckillPriceCent: 90, Quantity: 7, StartAt: now.Add(-time.Minute), EndAt: now.Add(time.Hour)}, "merchant")
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestTask5bConsumerDispatchesPromotionPrepare(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	ctx := context.Background()
	row := configurePromotionForTest(t, s, 9701)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	d := promotionDelivery(t, s, row.ID)
	if err := h.HandleRocketMQ(ctx, d); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	activity, err := s.GetActivity(ctx, row.ID)
	if err != nil || activity.PromotionState != 2 || activity.Status != 2 {
		t.Fatalf("activity=%+v err=%v", activity, err)
	}
	if got := rdb.Get(ctx, seckill.StockKey(row.ID)).Val(); got != "7" {
		t.Fatalf("stock=%q", got)
	}
	// No durable isolation for a valid message.
	var isolated int64
	s.DB().Table("mall_failed_messages").Count(&isolated)
	if isolated != 0 {
		t.Fatalf("valid promotion isolated=%d", isolated)
	}
}

func TestTask5bConsumerIsolatesMalformedPromotionBeforeAck(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	ctx := context.Background()
	row := configurePromotionForTest(t, s, 9702)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	d := promotionDelivery(t, s, row.ID)
	// Tamper with the payload so the envelope no longer matches the frozen intent.
	var env mallmq.Envelope
	if err := json.Unmarshal(d.Raw, &env); err != nil {
		t.Fatal(err)
	}
	env.Payload = []byte(`{"schema_version":1,"activity_id":1}`)
	d.Raw, _ = json.Marshal(env)
	d.Event = env
	if err := h.HandleRocketMQ(ctx, d); err != nil {
		t.Fatalf("malformed promotion must isolate, not fail: %v", err)
	}
	var body []byte
	if err := s.DB().Raw("SELECT body FROM mall_failed_messages WHERE source=? AND message_id=?", d.Topic, d.MessageID).Row().Scan(&body); err != nil {
		t.Fatal("malformed promotion not isolated", err)
	}
	if string(body) != string(d.Raw) {
		t.Fatal("isolated body differs from raw")
	}
	activity, _ := s.GetActivity(ctx, row.ID)
	if activity.PromotionState != 1 || activity.Status != 1 {
		t.Fatalf("malformed promotion activated: %+v", activity)
	}
}

func TestTask5bConsumerPromotionDependencyErrorNotAcked(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ctx := context.Background()
	row := configurePromotionForTest(t, s, 9703)
	// Without the Redis dependency injected the prepare core fails closed; that is
	// a dependency error and must remain unacknowledged.
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	d := promotionDelivery(t, s, row.ID)
	ctxRun, cancel := context.WithCancel(context.Background())
	defer cancel()
	rx := &task3Receiver{ds: []mallmq.Delivery{d}, cancel: cancel}
	if err := h.RunRocketMQ(ctxRun, rx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if rx.acks != 0 {
		t.Fatalf("dependency error ACKed: %d", rx.acks)
	}
	var isolated int64
	s.DB().Table("mall_failed_messages").Count(&isolated)
	if isolated != 0 {
		t.Fatalf("dependency error poisoned: %d", isolated)
	}
	_ = ctx
}

func TestTask5bConsumerStoppedActivityIsIsolatedNotRetried(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	ctx := context.Background()
	row := configurePromotionForTest(t, s, 9705)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	d := promotionDelivery(t, s, row.ID)
	// The activity is stopped before its prepare is delivered. The deterministic
	// rejection must be durably isolated and ACKed, never redelivered forever.
	if err := s.StopPromotion(ctx, row.ID, 1, time.Now()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	ctxRun, cancel := context.WithCancel(context.Background())
	defer cancel()
	rx := &task3Receiver{ds: []mallmq.Delivery{d}, cancel: cancel}
	if err := h.RunRocketMQ(ctxRun, rx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if rx.acks != 1 {
		t.Fatalf("stopped prepare not ACKed after isolation: %d", rx.acks)
	}
	var body []byte
	if err := s.DB().Raw("SELECT body FROM mall_failed_messages WHERE source=? AND message_id=?", d.Topic, d.MessageID).Row().Scan(&body); err != nil {
		t.Fatal("stopped prepare not isolated", err)
	}
	if string(body) != string(d.Raw) {
		t.Fatal("isolated body differs from raw")
	}
}

func TestTask5bConsumerStateDriftIsIsolatedNotRetried(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	row := configurePromotionForTest(t, s, 9706)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	d := promotionDelivery(t, s, row.ID)
	// Durable snapshot drift (the goods pointer no longer targets the activity) is
	// a deterministic rejection and must not loop unacked.
	if err := s.DB().Exec("UPDATE goods SET active_promotion_id=999 WHERE id=9706").Error; err != nil {
		t.Fatal(err)
	}
	ctxRun, cancel := context.WithCancel(context.Background())
	defer cancel()
	rx := &task3Receiver{ds: []mallmq.Delivery{d}, cancel: cancel}
	if err := h.RunRocketMQ(ctxRun, rx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if rx.acks != 1 {
		t.Fatalf("drifted prepare not ACKed after isolation: %d", rx.acks)
	}
	var isolated int64
	s.DB().Table("mall_failed_messages").Where("message_id=?", d.MessageID).Count(&isolated)
	if isolated != 1 {
		t.Fatalf("drifted prepare not isolated: %d", isolated)
	}
}

func TestTask5bConsumerReservationPathStillWorks(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
	ev.EventID = "seckill.reservation:" + ev.Voucher
	ev.TransportVersion = 2
	ev.PolicyVersion = 1
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	d := task3Delivery(ev, "broker-reservation-still")
	if err := h.HandleRocketMQ(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if ticket, err := s.GetTicket(context.Background(), ev.Voucher); err != nil || ticket == nil {
		t.Fatalf("reservation no longer dispatched: %v", err)
	}
}

// promotionPublisher records published promotion intents for the relay loop.
type promotionPublisher struct {
	topics []string
	envs   []mallmq.Envelope
}

func (p *promotionPublisher) Publish(_ context.Context, topic string, env mallmq.Envelope, _ time.Time) error {
	p.topics = append(p.topics, topic)
	p.envs = append(p.envs, env)
	return nil
}
func (p *promotionPublisher) Close() error { return nil }

func TestTask5bConsumerPromotionRelayLoopPublishes(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	s.SetPromotionRedis(rdb)
	row := configurePromotionForTest(t, s, 9704)
	pub := &promotionPublisher{}
	// Drive one deterministic relay pass; the loop wrapper shares this exact call.
	if err := s.RelayPromotionIntents(context.Background(), pub, time.Now(), 10); err != nil {
		t.Fatalf("relay: %v", err)
	}
	if len(pub.topics) != 1 || pub.topics[0] != seckill.PromotionTopic || pub.envs[0].AggregateID != fmt.Sprint(row.ID) {
		t.Fatalf("relay published=%v envs=%v", pub.topics, pub.envs)
	}
	// The relay loop is wired and exits on a canceled context without panicking.
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.RunPromotionRelayLoop(ctx, pub, time.Millisecond)
}
