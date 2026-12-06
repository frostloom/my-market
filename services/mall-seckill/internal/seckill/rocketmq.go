package seckill

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/frostloom/my-market/pkg/mallmq"
	"time"
)

const (
	RocketMQTopic        = "mall_seckill_orders_v2"
	RocketMQGroup        = "mall_seckill_persist_v2"
	ReservationEventType = "seckill.reservation"

	// AcceptedFactType is the Kafka analysis/audit fact. It drives no business:
	// a consumer that created orders from it would build them from a stream
	// that is allowed to lag, drop and duplicate. The RocketMQ command above is
	// the only driver.
	AcceptedFactType = "seckill.reservation.accepted"

	// ReleaseRequestedType is the RocketMQ command that releases a reservation.
	// It is a distinct message because Trade decides what a release does from
	// the type; a release that looked like a create would take a second unit.
	ReleaseRequestedType = "seckill.reservation.release_requested"
)

type RocketMQProducer struct {
	publisher mallmq.Publisher
	ping      func(context.Context) error
}

func NewRocketMQProducer(p mallmq.Publisher, ping func(context.Context) error) *RocketMQProducer {
	return &RocketMQProducer{publisher: p, ping: ping}
}
func (*RocketMQProducer) TransportVersion() uint32 { return TransportRocketMQ }
func (p *RocketMQProducer) Publish(ctx context.Context, _ string, raw []byte) error {
	var ev ReservationEventV2
	var fields map[string]json.RawMessage
	err := json.Unmarshal(raw, &fields)
	if err == nil {
		err = ValidateVersionFields(fields)
	}
	if err == nil {
		err = json.Unmarshal(raw, &ev)
	}
	if err == nil {
		err = ev.ValidateVersions()
	}
	if err == nil && ev.TransportVersion != TransportRocketMQ {
		err = errors.New("RocketMQ requires explicit transport2 event")
	}
	if err != nil {
		return &DefinitelyNotSentError{Cause: err}
	}
	if p == nil || p.publisher == nil {
		return &DefinitelyNotSentError{Cause: errors.New("RocketMQ publisher unavailable")}
	}
	env := mallmq.Envelope{EventID: ev.EventID, EventType: ReservationEventType, SchemaVersion: 2, AggregateID: ev.Voucher, AggregateVersion: 1, OccurredAtMs: ev.CreatedAtMs, Payload: append([]byte(nil), raw...)}
	err = p.publisher.Publish(ctx, RocketMQTopic, env, time.Time{})
	if err == nil {
		return nil
	}
	if mallmq.DefinitelyNotSent(err) {
		return &DefinitelyNotSentError{Cause: err}
	}
	// Shield ANY nested older marker once the transport says outcome uncertain.
	return &attemptedSendError{cause: err}
}
func (p *RocketMQProducer) Ping(ctx context.Context) error {
	if p == nil || p.ping == nil {
		return errors.New("RocketMQ route readiness unavailable")
	}
	return p.ping(ctx)
}

// MQPublisher exposes the underlying transport publisher for owned relays
// (promotion.prepare). It is nil unless RocketMQ was explicitly selected.
func (p *RocketMQProducer) MQPublisher() mallmq.Publisher {
	if p == nil {
		return nil
	}
	return p.publisher
}
func (p *RocketMQProducer) Close() error {
	if p == nil || p.publisher == nil {
		return nil
	}
	return p.publisher.Close()
}
