// analytics 包的契约测试：共享分析事件信封 v1。
//
// 信封是 Kafka 事实/行为与 Outbox 事实共用的运输形状。它必须做到三件事，缺
// 任何一件，下游的每一条分析链路都要各写一次防御：
//   - 必填字段缺失时构造即失败（一条缺 event_id 的消息进了 Kafka，永远无法去重）；
//   - 词表外的 kind/domain_owner 被拒绝（拼错的 domain_owner 会让报表静默归错人）；
//   - 解码时遇到未知字段是明确拒绝，而不是静默丢弃（多出来的字段可能就是新版本
//     依赖的业务锚点）。
//
// 每个测试写明会让它失败的实现改动。
package analytics_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/analytics"
)

func valid() analytics.Envelope {
	return analytics.Envelope{
		EventID:          "evt-1",
		BusinessID:       "order-7",
		IdempotencyKey:   "order-7:line-1",
		DomainOwner:      analytics.OwnerCommerceTrade,
		Kind:             analytics.KindFact,
		Type:             "OrderPaid",
		Version:          "v1",
		OccurredAt:       time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC),
		Producer:         "trade-service",
		AggregateID:      "order-7",
		AggregateVersion: "3",
		Payload:          json.RawMessage(`{"orderId":7}`),
	}
}

// Fails if the required-field rule is dropped. A message with no event_id can
// never be deduplicated, and every consumer would have to defend itself.
func TestEnvelopeRequiresEveryMandatoryField(t *testing.T) {
	envelope := valid()
	if err := envelope.Validate(); err != nil {
		t.Fatalf("a complete envelope was refused: %v", err)
	}

	for _, missing := range []string{
		"event_id", "business_id", "idempotency_key", "domain_owner", "kind",
		"type", "version", "producer", "aggregate_id", "aggregate_version",
	} {
		broken := valid()
		switch missing {
		case "event_id":
			broken.EventID = ""
		case "business_id":
			broken.BusinessID = " "
		case "idempotency_key":
			broken.IdempotencyKey = ""
		case "domain_owner":
			broken.DomainOwner = ""
		case "kind":
			broken.Kind = ""
		case "type":
			broken.Type = ""
		case "version":
			broken.Version = ""
		case "producer":
			broken.Producer = ""
		case "aggregate_id":
			broken.AggregateID = ""
		case "aggregate_version":
			broken.AggregateVersion = ""
		}
		if err := broken.Validate(); err == nil {
			t.Fatalf("an envelope without %s was accepted", missing)
		}
	}
}

// Fails if occurred_at is allowed to be zero. A fact with no time cannot be
// placed in any window, and a zero time silently lands in year 1.
func TestEnvelopeRequiresAnOccurredAt(t *testing.T) {
	envelope := valid()
	envelope.OccurredAt = time.Time{}

	if err := envelope.Validate(); err == nil {
		t.Fatal("an envelope with no occurred_at was accepted")
	}
}

// Fails if an unknown kind is accepted. The kind decides how a consumer treats
// the message; an unrecognised one would be neither command nor fact nor
// behavior nor wakeup.
func TestEnvelopeRejectsAnUnknownKind(t *testing.T) {
	envelope := valid()
	envelope.Kind = "telemetry"

	if err := envelope.Validate(); err == nil {
		t.Fatal("an envelope with an unknown kind was accepted")
	}
}

// Fails if an unknown domain owner is accepted. A typo in the owner makes the
// payload's authority ambiguous and files the event under no domain at all.
func TestEnvelopeRejectsAnUnknownDomainOwner(t *testing.T) {
	envelope := valid()
	envelope.DomainOwner = "commerce/everything"

	if err := envelope.Validate(); err == nil {
		t.Fatal("an envelope with an unknown domain owner was accepted")
	}
}

// Fails if the payload is not validated. A payload that is not JSON cannot be
// parsed by the sink or by any consumer, and finding that out at ingest is far
// cheaper than finding it out in ClickHouse.
func TestEnvelopeRejectsAnInvalidPayload(t *testing.T) {
	envelope := valid()
	envelope.Payload = json.RawMessage(`{not json`)

	if err := envelope.Validate(); err == nil {
		t.Fatal("an envelope with an invalid payload was accepted")
	}
}

// Fails if decoding silently drops an unknown field. A newer producer's extra
// field may be the anchor the consumer needs; dropping it makes the consumer
// read a message that is missing data it was told to expect.
func TestDecodeRejectsAnUnknownField(t *testing.T) {
	raw := []byte(`{
		"event_id":"evt-1","business_id":"order-7","idempotency_key":"order-7:line-1",
		"domain_owner":"commerce/trade","kind":"fact","type":"OrderPaid","version":"v1",
		"occurred_at":"2026-12-07T10:00:00Z","producer":"trade-service",
		"aggregate_id":"order-7","aggregate_version":"3","payload":{"orderId":7},
		"unexpected":"value"
	}`)

	if _, err := analytics.Decode(raw); err == nil {
		t.Fatal("an envelope with an unknown field was decoded")
	}
}

// Fails if decoding accepts a message that Validate would refuse. Decoding is
// the consumer's door, and a door that skips the check lets a malformed message
// reach business code.
func TestDecodeValidates(t *testing.T) {
	raw := []byte(`{"event_id":"evt-1"}`)

	if _, err := analytics.Decode(raw); err == nil {
		t.Fatal("an incomplete envelope was decoded")
	}
}

// Fails if a round-trip changes the envelope. The producer and the consumer
// must agree on every field, including the optional context.
func TestEnvelopeRoundTrips(t *testing.T) {
	envelope := valid()
	envelope.Context = &analytics.Context{
		SubjectID:   "subject-1",
		Traceparent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
	}

	encoded, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	decoded, err := analytics.Decode(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded.Context == nil || decoded.Context.SubjectID != "subject-1" {
		t.Fatalf("context was lost: %+v", decoded.Context)
	}
	if !decoded.OccurredAt.Equal(envelope.OccurredAt) {
		t.Fatalf("occurred_at changed: %v != %v", decoded.OccurredAt, envelope.OccurredAt)
	}
}
