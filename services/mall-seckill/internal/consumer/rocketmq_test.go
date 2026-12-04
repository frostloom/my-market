package consumer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/frostloom/my-market/services/mall-seckill/internal/consumer"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store/storetest"
	"github.com/segmentio/kafka-go"
	"gorm.io/gorm"
	"io"
	"testing"
	"time"
)

func task3Delivery(ev seckill.OrderEvent, id string) mallmq.Delivery {
	b, _ := json.Marshal(ev)
	e := mallmq.Envelope{EventID: ev.EventID, EventType: seckill.ReservationEventType, SchemaVersion: 2, AggregateID: ev.Voucher, AggregateVersion: 1, OccurredAtMs: ev.CreatedAtMs, Payload: b}
	raw, _ := json.Marshal(e)
	return mallmq.Delivery{Event: e, Raw: raw, MessageID: id, Topic: seckill.RocketMQTopic}
}
func TestTask3AckRedeliveryReusesOneTicketAndIntent(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
	ev.EventID = "seckill.reservation:" + ev.Voucher
	ev.TransportVersion = 2
	ev.PolicyVersion = 1
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	d := task3Delivery(ev, "broker-replay")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rx := &task3Receiver{ds: []mallmq.Delivery{d}, cancel: cancel, repeat: true}
	rx.ack = func(mallmq.Delivery) error {
		if rx.acks == 1 {
			return errors.New("ACK failure")
		}
		cancel()
		return nil
	}
	if err := h.RunRocketMQ(ctx, rx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if rx.acks != 2 || h.Stats().Persisted != 1 || h.Stats().AlreadyPersisted != 1 {
		t.Fatal("ACK failure did not replay idempotently", rx.acks, h.Stats())
	}
	var n int64
	s.DB().Table("seckill_orders").Count(&n)
	if n != 1 {
		t.Fatal(n)
	}
	rows, err := s.PullOutbox(context.Background(), store.OutboxCreateOrder, time.Now().Add(time.Hour), 10)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, len(rows))
	}
	decoded, err := store.DecodeOrderEvent(rows[0].Payload)
	if err != nil || decoded != ev {
		t.Fatal("intent lost versions", err, decoded)
	}
	// Legacy redelivery of the same voucher must not create or increment again.
	legacy := ev
	legacy.EventID = ""
	legacy.TransportVersion = 0
	legacy.PolicyVersion = 0
	if err := h.Handle(context.Background(), message(legacy, 1)); err != nil {
		t.Fatal(err)
	}
	s.DB().Table("seckill_orders").Count(&n)
	if n != 1 {
		t.Fatal("legacy collided into a new ticket")
	}
	calls := 0
	orders := &storetest.FakeOrderState{CreateFn: func(_ context.Context, r *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
		calls++
		return &mallv1.OrderReply{OrderNo: r.Voucher}, nil
	}}
	if err := h.ProcessOutbox(context.Background(), orders, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := h.ProcessOutbox(context.Background(), orders, time.Now().Add(time.Hour)); err != nil || calls != 1 {
		t.Fatal("duplicate authority creation", calls, err)
	}
}

func TestTask3IsolationFailureMismatchAndDependenciesNeverAck(t *testing.T) {
	for _, kind := range []string{"write_failure", "body_mismatch", "sql_dependency", "policy2"} {
		t.Run(kind, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			h := consumer.NewHandler(s, rdb, logger(io.Discard))
			ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
			ev.EventID = "seckill.reservation:" + ev.Voucher
			ev.TransportVersion = 2
			ev.PolicyVersion = 1
			d := task3Delivery(ev, "broker-fail")
			switch kind {
			case "write_failure":
				s.DB().Exec("DROP TABLE mall_failed_messages")
				d.Raw = []byte{0xff}
				d.ValidationError = errors.New("malformed")
			case "body_mismatch":
				if err := s.IsolateFailedMessage(context.Background(), d.Topic, d.MessageID, []byte("original"), errors.New("malformed")); err != nil {
					t.Fatal(err)
				}
				d.Raw = []byte("replacement")
				d.ValidationError = errors.New("malformed")
			case "sql_dependency":
				if err := s.DB().Callback().Create().Before("gorm:create").Register("task3:dependency", func(tx *gorm.DB) {
					if tx.Statement.Table == "seckill_orders" {
						tx.AddError(errors.New("SQL unavailable"))
					}
				}); err != nil {
					t.Fatal(err)
				}
				defer s.DB().Callback().Create().Remove("task3:dependency")
			case "policy2":
				ev.PolicyVersion = 2
				ev.OrdinaryPriceCent = 200
				ev.DiscountDeadlineMs = ev.CreatedAtMs + 60000
				ev.AllocationID = 1
				ev.PromotionVersion = 1
				d = task3Delivery(ev, d.MessageID)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rx := &task3Receiver{ds: []mallmq.Delivery{d}, cancel: cancel}
			if err := h.RunRocketMQ(ctx, rx); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if rx.acks != 0 {
				t.Fatal("failure ACKed", kind)
			}
			if kind == "sql_dependency" || kind == "policy2" {
				var n int64
				s.DB().Table("mall_failed_messages").Count(&n)
				if n != 0 {
					t.Fatal("dependency/notready poisoned")
				}
			}
		})
	}
}

func TestTask3Policy2OutboxDoesNotCallLegacyAuthority(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
	ev.EventID = "seckill.reservation:" + ev.Voucher
	ev.TransportVersion = 2
	ev.PolicyVersion = 2
	ev.OrdinaryPriceCent = 200
	ev.DiscountDeadlineMs = ev.CreatedAtMs + 60000
	ev.AllocationID = 1
	ev.PromotionVersion = 1
	b, _ := json.Marshal(ev)
	if err := s.DB().Exec("INSERT INTO seckill_outbox(voucher_no,kind,payload,next_run_at) VALUES(?,1,?,NOW(3))", ev.Voucher, string(b)).Error; err != nil {
		t.Fatal(err)
	}
	calls := 0
	orders := &storetest.FakeOrderState{CreateFn: func(context.Context, *mallv1.CreateSeckillOrderReq) (*mallv1.OrderReply, error) {
		calls++
		return nil, nil
	}}
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	err := h.ProcessOutbox(context.Background(), orders, time.Now().Add(time.Hour))
	if !errors.Is(err, seckill.ErrPolicyNotReady) || calls != 0 {
		t.Fatal("policy2 legacy downgrade", calls, err)
	}
}

type task3SelectedRelay struct {
	republisher
	transport uint32
}

func (p *task3SelectedRelay) TransportVersion() uint32 { return p.transport }
func TestTask3RelayTransportNeverMigratesPending(t *testing.T) {
	for _, transport := range []uint32{0, 2} {
		t.Run(string(rune('0'+transport)), func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			ctx := context.Background()
			id := storetest.SeedActivity(t, s, 5, 0)
			legacy := event(id, '1')
			versioned := event(id, '2')
			versioned.EventID = "seckill.reservation:" + versioned.Voucher
			versioned.TransportVersion = 2
			versioned.PolicyVersion = 1
			originals := map[string]string{}
			for _, ev := range []seckill.OrderEvent{legacy, versioned} {
				b, _ := json.Marshal(ev)
				originals[ev.Voucher] = string(b)
				rdb.HSet(ctx, seckill.PendingKey(id), ev.Voucher, b)
				rdb.HSet(ctx, seckill.BuyerKey(id), ev.TenantID, ev.Voucher)
			}
			h := consumer.NewHandler(s, rdb, logger(io.Discard))
			p := &task3SelectedRelay{transport: transport}
			if err := h.ProcessRepublish(ctx, p, time.UnixMilli(legacy.CreatedAtMs).Add(61*time.Second)); err != nil {
				t.Fatal(err)
			}
			wanted, skipped := legacy, versioned
			if transport == 2 {
				wanted, skipped = versioned, legacy
			}
			if p.calls != 1 || string(p.payloads[0]) != originals[wanted.Voucher] {
				t.Fatal("transport mismatch or payload regenerated", p.calls)
			}
			if rdb.HExists(ctx, seckill.PendingTriesKey(id), skipped.Voucher).Val() || rdb.HGet(ctx, seckill.PendingKey(id), skipped.Voucher).Val() != originals[skipped.Voucher] {
				t.Fatal("foreign transport touched")
			}
		})
	}
}

func TestTask3EnvelopeMappingMismatchDurablyIsolated(t *testing.T) {
	for _, field := range []string{"event_id", "event_type", "schema_version", "aggregate_id", "aggregate_version", "occurred_at_ms", "payload_event_id"} {
		t.Run(field, func(t *testing.T) {
			s, rdb, _ := storetest.New(t)
			h := consumer.NewHandler(s, rdb, logger(io.Discard))
			ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
			ev.EventID = "seckill.reservation:" + ev.Voucher
			ev.TransportVersion = 2
			ev.PolicyVersion = 1
			d := task3Delivery(ev, "broker-map-"+field)
			switch field {
			case "event_id":
				d.Event.EventID = "foreign"
			case "event_type":
				d.Event.EventType = "foreign"
			case "schema_version":
				d.Event.SchemaVersion = 1
			case "aggregate_id":
				d.Event.AggregateID = "foreign"
			case "aggregate_version":
				d.Event.AggregateVersion = 2
			case "occurred_at_ms":
				d.Event.OccurredAtMs++
			case "payload_event_id":
				ev.EventID = "foreign"
				d.Event.Payload, _ = json.Marshal(ev)
			}
			d.Raw, _ = json.Marshal(d.Event)
			if err := h.HandleRocketMQ(context.Background(), d); err != nil {
				t.Fatal(err)
			}
			var body []byte
			if err := s.DB().Raw("SELECT body FROM mall_failed_messages WHERE source=? AND message_id=?", d.Topic, d.MessageID).Row().Scan(&body); err != nil || !bytes.Equal(body, d.Raw) {
				t.Fatal("mapping poison raw not durable", err)
			}
			ticket, err := s.GetTicket(context.Background(), ev.Voucher)
			if err != nil || ticket != nil {
				t.Fatal("bad mapping persisted", err)
			}
		})
	}
}

func TestTask3MixedBatchAndDeterministicConflictDurable(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
	ev.EventID = "seckill.reservation:" + ev.Voucher
	ev.TransportVersion = 2
	ev.PolicyVersion = 1
	first := task3Delivery(ev, "broker-good")
	conflict := ev
	conflict.PriceCent++
	bad := task3Delivery(conflict, "broker-conflict")
	poison := mallmq.Delivery{Topic: seckill.RocketMQTopic, MessageID: "broker-bad-envelope", Raw: []byte{0xff, 0}, ValidationError: errors.New("bad envelope")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rx := &task3Receiver{ds: []mallmq.Delivery{poison, first, bad}, cancel: cancel}
	rx.ack = func(d mallmq.Delivery) error {
		if d.MessageID == first.MessageID {
			ticket, err := s.GetTicket(context.Background(), ev.Voucher)
			if err != nil || ticket == nil {
				t.Fatal("business ACK before commit")
			}
			return nil
		}
		var body []byte
		if err := s.DB().Raw("SELECT body FROM mall_failed_messages WHERE source=? AND message_id=?", d.Topic, d.MessageID).Row().Scan(&body); err != nil || !bytes.Equal(body, d.Raw) {
			t.Fatal("poison/conflict ACK before exact raw isolation", err)
		}
		return nil
	}
	if err := h.RunRocketMQ(ctx, rx); !errors.Is(err, context.Canceled) || rx.acks != 3 {
		t.Fatal("per-item processing lost batch", err, rx.acks)
	}
	var n int64
	s.DB().Table("seckill_orders").Count(&n)
	if n != 1 {
		t.Fatal("conflict created another ticket")
	}
}

func TestTask3DurableRawBeforeAck(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	runner, ok := any(h).(interface {
		RunRocketMQ(context.Context, mallmq.Receiver) error
	})
	if !ok {
		t.Fatal("missing RunRocketMQ durable isolation")
	}
	raw := []byte{0xff, 0, 1, 'x'}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rx := &task3Receiver{ds: []mallmq.Delivery{{MessageID: "broker-poison", Topic: "mall_seckill_orders_v2", Raw: raw, ValidationError: errors.New("malformed")}}, cancel: cancel}
	rx.ack = func(d mallmq.Delivery) error {
		var body []byte
		if err := s.DB().Raw("SELECT body FROM mall_failed_messages WHERE source=? AND message_id=?", d.Topic, d.MessageID).Row().Scan(&body); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(body, raw) {
			t.Fatal("ACK before durable original binary body", body)
		}
		return nil
	}
	if err := runner.RunRocketMQ(ctx, rx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if rx.acks != 1 {
		t.Fatal("poison not ACKed after isolation", rx.acks)
	}
}

type task3Receiver struct {
	ds     []mallmq.Delivery
	cancel context.CancelFunc
	ack    func(mallmq.Delivery) error
	acks   int
	repeat bool
}

func (r *task3Receiver) Receive(ctx context.Context, _ int32, _ time.Duration) ([]mallmq.Delivery, error) {
	if r.ds == nil {
		r.cancel()
		return nil, ctx.Err()
	}
	ds := r.ds
	if !r.repeat {
		r.ds = nil
	}
	return ds, nil
}
func (r *task3Receiver) Ack(_ context.Context, d mallmq.Delivery) error {
	r.acks++
	if r.ack != nil {
		return r.ack(d)
	}
	return nil
}
func (r *task3Receiver) Close() error { return nil }

func TestTask3HandleEventDoesNotSilentlyDowngrade(t *testing.T) {
	s, rdb, _ := storetest.New(t)
	ev := event(storetest.SeedActivity(t, s, 2, 0), '1')
	b, _ := json.Marshal(ev)
	var fields map[string]any
	json.Unmarshal(b, &fields)
	fields["event_id"] = "seckill.reservation:" + ev.Voucher
	fields["transport_version"] = 2
	fields["policy_version"] = 2
	fields["ordinary_price_cent"] = 200
	fields["discount_deadline_ms"] = ev.CreatedAtMs + 60000
	fields["allocation_id"] = 1
	fields["promotion_version"] = 1
	b, _ = json.Marshal(fields)
	h := consumer.NewHandler(s, rdb, logger(io.Discard))
	// Interface assertion makes RED behavioral/compilable before adding the seam.
	handler, ok := any(h).(interface {
		HandleEvent(context.Context, []byte) error
	})
	if !ok {
		t.Fatal("missing raw HandleEvent persistence seam")
	}
	err := handler.HandleEvent(context.Background(), b)
	if err == nil || !errors.Is(err, seckill.ErrPolicyNotReady) {
		t.Fatalf("policy2 must be explicitly not-ready: %v", err)
	}
	ticket, err := s.GetTicket(context.Background(), ev.Voucher)
	if err != nil || ticket != nil {
		t.Fatal("policy2 called legacy persistence")
	}
	if err = h.Handle(context.Background(), kafka.Message{Value: b}); err != nil {
		t.Fatal("Kafka deterministic foreign transport must audit and commit", err)
	}
}
