package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
	"gorm.io/gorm"
)

type fakePublisher struct {
	send func(context.Context, string, mallmq.Envelope, time.Time) error
}

func (p *fakePublisher) Publish(c context.Context, t string, e mallmq.Envelope, a time.Time) error {
	return p.send(c, t, e, a)
}
func (*fakePublisher) Close() error { return nil }
func messageEvent(id string) mallmq.Envelope {
	return mallmq.Envelope{EventID: id, EventType: "order_work", SchemaVersion: 1, AggregateID: "M20261129000000000001", AggregateVersion: 1, OccurredAtMs: 1795900000123, Payload: json.RawMessage(`{"a":1,"b":2}`)}
}
func enqueueMessage(t *testing.T, s *Store, e mallmq.Envelope, topic string, at time.Time) {
	t.Helper()
	if err := s.db.Transaction(func(tx *gorm.DB) error { return s.EnqueueMessageTx(context.Background(), tx, e, topic, at) }); err != nil {
		t.Fatal(err)
	}
}
func taskCount(t *testing.T, s *Store, table string) int64 {
	t.Helper()
	var n int64
	if err := s.db.Table(table).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}
func cleanMessageTasks(t *testing.T) *Store {
	t.Helper()
	s := openOrderTestStore(t)
	var schema string
	if err := s.db.Raw("SELECT DATABASE()").Scan(&schema).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(schema, "market_rmq_order_") || len(schema) != len("market_rmq_order_")+32 || strings.Trim(strings.TrimPrefix(schema, "market_rmq_order_"), "0123456789abcdef") != "" {
		t.Fatal("new task tests require parent-owned disposable order schema")
	}
	for _, table := range []string{"mall_message_outbox", "mall_deadline_tasks"} {
		if err := s.db.Exec("DELETE FROM " + table).Error; err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestMessageOutboxRejectsInvalidBeforeSQL(t *testing.T) {
	s := openOrderTestStore(t)
	for _, tc := range []struct {
		e     mallmq.Envelope
		topic string
		at    time.Time
	}{
		{mallmq.Envelope{}, "mall_order_work_v1", time.Time{}},
		{messageEvent("bad"), "mall_seckill_orders_v2", time.Time{}},
		{messageEvent("bad"), "mall_order_work_v1", time.Now()},
		{messageEvent("bad"), "mall_order_deadlines_v1", time.Time{}},
		{messageEvent("é"), "mall_order_work_v1", time.Time{}},
	} {
		if err := s.EnqueueMessageTx(context.Background(), s.db, tc.e, tc.topic, tc.at); err == nil {
			t.Errorf("accepted invalid enqueue topic=%s event=%s", tc.topic, tc.e.EventID)
		}
	}
	if err := s.RelayMessages(context.Background(), &fakePublisher{}, time.Now(), 0); err == nil {
		t.Error("accepted zero limit")
	}
}
func TestMessageOutboxRollbackAndImmutableReplay(t *testing.T) {
	s := cleanMessageTasks(t)
	ctx := context.Background()
	e := messageEvent("replay")
	abort := errors.New("rollback")
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := s.EnqueueMessageTx(ctx, tx, e, "mall_order_work_v1", time.Time{}); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if n := taskCount(t, s, "mall_message_outbox"); n != 0 {
		t.Fatalf("rollback retained %d", n)
	}
	enqueueMessage(t, s, e, "mall_order_work_v1", time.Time{})
	reordered := e
	reordered.Payload = json.RawMessage(`{ "b":2, "a":1 }`)
	enqueueMessage(t, s, reordered, "mall_order_work_v1", time.Time{})
	if n := taskCount(t, s, "mall_message_outbox"); n != 1 {
		t.Fatalf("replay rows=%d", n)
	}
	for _, mutate := range []func(*mallmq.Envelope){func(v *mallmq.Envelope) { v.Payload = json.RawMessage(`{"a":2}`) }, func(v *mallmq.Envelope) { v.EventType = "other" }, func(v *mallmq.Envelope) { v.AggregateID = "other" }, func(v *mallmq.Envelope) { v.AggregateVersion++ }, func(v *mallmq.Envelope) { v.SchemaVersion++ }, func(v *mallmq.Envelope) { v.OccurredAtMs++ }} {
		v := e
		mutate(&v)
		if err := s.EnqueueMessageTx(ctx, s.db, v, "mall_order_work_v1", time.Time{}); err == nil {
			t.Error("immutable conflict accepted")
		}
	}
	if err := s.EnqueueMessageTx(ctx, s.db, e, "mall_order_events_v1", time.Time{}); err == nil {
		t.Error("topic conflict accepted")
	}
}
func TestMessageOutboxWindowPastDueAndBoundedScan(t *testing.T) {
	s := cleanMessageTasks(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	// Far-future rows precede eligible work, but cannot starve it.
	for i := 0; i < 4; i++ {
		enqueueMessage(t, s, messageEvent(fmt.Sprintf("far-%d", i)), "mall_order_deadlines_v1", now.Add(25*time.Hour))
	}
	enqueueMessage(t, s, messageEvent("near"), "mall_order_deadlines_v1", now.Add(24*time.Hour))
	enqueueMessage(t, s, messageEvent("past"), "mall_order_deadlines_v1", now.Add(-time.Millisecond))
	enqueueMessage(t, s, messageEvent("normal"), "mall_order_events_v1", time.Time{})
	sent := map[string]int{}
	p := &fakePublisher{send: func(c context.Context, topic string, e mallmq.Envelope, at time.Time) error {
		sent[e.EventID]++
		if d, ok := c.Deadline(); !ok || time.Until(d) > 5*time.Second {
			t.Error("unbounded send")
		}
		if e.EventID == "past" && (topic != "mall_order_work_v1" || !at.IsZero()) {
			t.Error("past sent with delay")
		}
		return nil
	}}
	for i := 0; i < 3; i++ {
		if err := s.RelayMessages(context.Background(), p, now, 1); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 3 || sent["near"] != 1 || sent["past"] != 1 || sent["normal"] != 1 {
		t.Fatalf("sent=%v", sent)
	}
	if err := s.RelayMessages(context.Background(), p, now.Add(time.Hour), 100); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 7 {
		t.Fatalf("window recovery sent=%v", sent)
	}
}
