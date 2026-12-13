package seckill

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallmq"
)

func TestReleaseRequestedUsesStableCommandIdentity(t *testing.T) {
	publisher := &recordingReleasePublisher{}
	producer := NewRocketMQProducer(publisher, nil)
	voucher := "S20261213120000000001"
	occurredAt := time.UnixMilli(1797148800123)

	if err := producer.PublishReleaseRequested(context.Background(), voucher, ReleaseReasonActiveCampaign, occurredAt); err != nil {
		t.Fatal(err)
	}
	if publisher.calls != 1 || publisher.topic != RocketMQTopic {
		t.Fatalf("calls=%d topic=%q", publisher.calls, publisher.topic)
	}
	env := publisher.event
	if env.EventID != "seckill.reservation.release_requested:"+voucher ||
		env.EventType != ReleaseRequestedType ||
		env.SchemaVersion != 2 ||
		env.AggregateID != voucher ||
		env.AggregateVersion != 1 ||
		env.OccurredAtMs != occurredAt.UnixMilli() {
		t.Fatalf("envelope=%+v", env)
	}
	var payload map[string]any
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload) != 2 || payload["reservation_id"] != voucher || payload["reason"] != ReleaseReasonActiveCampaign {
		t.Fatalf("payload=%v", payload)
	}
}

func TestReleaseRequestedRejectsInvalidInputBeforeSend(t *testing.T) {
	publisher := &recordingReleasePublisher{}
	producer := NewRocketMQProducer(publisher, nil)
	at := time.UnixMilli(1797148800123)
	for _, tc := range []struct {
		name    string
		voucher string
		reason  string
		at      time.Time
	}{
		{name: "legacy voucher", voucher: "M20261213120000000001", reason: ReleaseReasonActiveCampaign, at: at},
		{name: "unknown reason", voucher: "S20261213120000000001", reason: "BUYER_CANCELLED", at: at},
		{name: "missing time", voucher: "S20261213120000000001", reason: ReleaseReasonActiveCampaign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := producer.PublishReleaseRequested(context.Background(), tc.voucher, tc.reason, tc.at)
			if !IsDefinitelyNotSent(err) {
				t.Fatalf("err=%v", err)
			}
		})
	}
	if publisher.calls != 0 {
		t.Fatalf("invalid commands reached transport: %d", publisher.calls)
	}
}

func TestReleaseRequestedMasksUncertainTransportOutcome(t *testing.T) {
	publisher := &recordingReleasePublisher{err: &DefinitelyNotSentError{Cause: errors.New("nested marker")}}
	producer := NewRocketMQProducer(publisher, nil)
	err := producer.PublishReleaseRequested(context.Background(), "S20261213120000000001",
		ReleaseReasonCampaignEnded, time.UnixMilli(1797148800123))
	if err == nil || IsDefinitelyNotSent(err) || publisher.calls != 1 {
		t.Fatalf("err=%v calls=%d", err, publisher.calls)
	}
}

type recordingReleasePublisher struct {
	calls   int
	topic   string
	event   mallmq.Envelope
	err     error
	deliver time.Time
}

func (p *recordingReleasePublisher) Publish(_ context.Context, topic string, event mallmq.Envelope, deliverAt time.Time) error {
	p.calls++
	p.topic = topic
	p.event = event
	p.deliver = deliverAt
	return p.err
}

func (*recordingReleasePublisher) Close() error { return nil }
