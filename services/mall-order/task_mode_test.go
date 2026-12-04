package main

import (
	"context"
	"errors"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-order/internal/taskworker"
	"testing"
	"time"
)

func TestTask4bModeFailClosedAndExclusiveLoops(t *testing.T) {
	for _, value := range []string{"", "legacy", "rocketmq"} {
		mode, e := parseOrderTaskMode(value)
		if e != nil {
			t.Fatal(e)
		}
		var calls []string
		loops := taskLoops{legacyFulfillment: func(context.Context) { calls = append(calls, "fulfillment") }, legacyTimeout: func(context.Context) { calls = append(calls, "timeout") }, relay: func(context.Context) { calls = append(calls, "relay") }}
		for _, loop := range loops.forMode(mode) {
			loop(context.Background())
		}
		if mode == "rocketmq" {
			if len(calls) != 1 || calls[0] != "relay" {
				t.Fatalf("MQ loops=%v", calls)
			}
		} else if len(calls) != 2 || calls[0] != "fulfillment" || calls[1] != "timeout" {
			t.Fatalf("legacy loops=%v", calls)
		}
	}
	for _, bad := range []string{"kafka", "RocketMQ", " legacy"} {
		if _, e := parseOrderTaskMode(bad); e == nil {
			t.Fatalf("bad mode accepted %q", bad)
		}
	}
}

type task4bPublisher struct {
	topic  string
	closed int
	err    error
	calls  int
}

func (p *task4bPublisher) Publish(_ context.Context, topic string, _ mallmq.Envelope, _ time.Time) error {
	p.topic = topic
	p.calls++
	return p.err
}
func (p *task4bPublisher) Close() error { p.closed++; return nil }
func TestTask4bTwoPublisherExclusiveRoutes(t *testing.T) {
	normal, delay := &task4bPublisher{}, &task4bPublisher{}
	p := &taskPublishers{normal: normal, delay: delay}
	for _, topic := range []string{taskworker.WorkTopic, taskworker.EventsTopic, taskworker.DeadlineTopic} {
		if e := p.Publish(context.Background(), topic, mallmq.Envelope{}, time.Time{}); e != nil {
			t.Fatal(e)
		}
	}
	if normal.calls != 2 || delay.calls != 1 {
		t.Fatalf("normal=%d delay=%d", normal.calls, delay.calls)
	}
	normal.err = errors.New("broker failed")
	if e := p.Publish(context.Background(), taskworker.WorkTopic, mallmq.Envelope{}, time.Time{}); e == nil {
		t.Fatal("failure swallowed")
	}
	if delay.calls != 1 {
		t.Fatal("fallback publish")
	}
	if e := p.Publish(context.Background(), "unknown", mallmq.Envelope{}, time.Time{}); e == nil {
		t.Fatal("unknown route accepted")
	}
	_ = p.Close()
	_ = p.Close()
	if normal.closed != 1 || delay.closed != 1 {
		t.Fatal("close not idempotent")
	}
}
func TestTask4bMQSchemaReadiness(t *testing.T) {
	s := openOrderTestStore(t)
	if e := s.ValidateMQSchema(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e := s.db.Exec("ALTER TABLE fulfillment_tasks DROP INDEX idx_lease_generation").Error; e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		s.db.Exec("ALTER TABLE fulfillment_tasks ADD INDEX idx_lease_generation(lease_until,generation)")
	})
	if e := s.ValidateMQSchema(context.Background()); e == nil {
		t.Fatal("missing lease index accepted")
	}
}
