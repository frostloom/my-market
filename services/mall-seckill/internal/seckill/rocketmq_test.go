package seckill

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/frostloom/my-market/pkg/mallmq"
	"testing"
	"time"
)

type task3Publisher struct {
	calls int
	err   error
	event mallmq.Envelope
}

func (p *task3Publisher) Publish(_ context.Context, _ string, e mallmq.Envelope, _ time.Time) error {
	p.calls++
	p.event = e
	return p.err
}
func (*task3Publisher) Close() error { return nil }
func task3Raw() []byte {
	b, _ := json.Marshal(OrderEvent{Voucher: "M20261127120000000001", ActivityID: 1, TenantID: 2, GoodsID: 9113, PriceCent: 100, ItemType: 1, CreatedAtMs: 1795771200123, EventID: "seckill.reservation:M20261127120000000001", TransportVersion: 2, PolicyVersion: 1})
	return b
}
func TestTask3RocketProducerExplicitOnlyAndUncertainShield(t *testing.T) {
	f := &task3Publisher{}
	p := NewRocketMQProducer(f, nil)
	for _, raw := range [][]byte{[]byte(`{}`), []byte(`{"transport_version":2}`)} {
		if err := p.Publish(context.Background(), "1", raw); !IsDefinitelyNotSent(err) || f.calls != 0 {
			t.Fatal("legacy/partial sent", err, f.calls)
		}
	}
	f.err = &DefinitelyNotSentError{Cause: errors.New("nested old zero-send assertion from attempted transport")}
	if err := p.Publish(context.Background(), "1", task3Raw()); err == nil || IsDefinitelyNotSent(err) || f.calls != 1 {
		t.Fatal("nested marker triggered release", err, f.calls)
	}
	f.err = nil
	if err := p.Publish(context.Background(), "1", task3Raw()); err != nil {
		t.Fatal(err)
	}
	if f.event.EventID != "seckill.reservation:M20261127120000000001" || string(f.event.Payload) != string(task3Raw()) {
		t.Fatal("immutable payload changed")
	}
}

func TestTask3KafkaRejectsVersionedBeforeSend(t *testing.T) {
	p := NewKafkaProducer([]string{"127.0.0.1:1"}, "seckill.orders", nil)
	defer p.Close()
	if err := p.Publish(context.Background(), "1", task3Raw()); !IsDefinitelyNotSent(err) {
		t.Fatal("Kafka attempted transport2", err)
	}
}

func TestTask3TransportSelectionNoFallback(t *testing.T) {
	getter := func(key string) string {
		if key == "SECKILL_TRANSPORT" {
			return "unknown"
		}
		return ""
	}
	parser := ParseTransport
	if _, err := parser(getter); err == nil {
		t.Fatal("unknown selected transport accepted/fell back")
	}
}
