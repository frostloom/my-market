// behavior-collector 的契约测试：浏览器行为进入 Kafka 的唯一入口。
//
// 这个入口存在的理由是"浏览器不直连 Kafka"。因此它必须自己挡住五类东西，
// 每一类漏过去都会在下游变成一条无法纠正的记录：
//   - 伪造的主体：context.subject_id 只能来自已验证 token，不能来自请求体；
//   - 未同意：没有 consent 的主体，其行为一条也不能落 Kafka；
//   - 未知 Schema：不在行为目录里的 type 没有所有者，也就没有权威；
//   - 自由文本/PII：page_route 是规范化路由，不是带 query 的 URL；消息正文、
//     邮箱、电话、token 从来不是声明字段；
//   - Bot 与重复：机器流量不产生行为，同一 event_id 不产生第二条。
//
// 每个测试写明会让它失败的实现改动。
package behaviorcollector_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/analytics"
	"github.com/frostloom/my-market/pkg/kafka"
	behaviorcollector "github.com/frostloom/my-market/services/analytics/behavior-collector"
	"github.com/prometheus/client_golang/prometheus"
)

// recordingPublisher is an in-memory Publisher. It records exactly what would
// have been written, so a test can assert on the bytes that would reach Kafka.
type recordingPublisher struct {
	mu      sync.Mutex
	records []kafka.Record
	err     error
}

func (p *recordingPublisher) PublishMany(_ context.Context, records []kafka.Record) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	p.records = append(p.records, records...)
	return nil
}

func (p *recordingPublisher) published() []kafka.Record {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]kafka.Record(nil), p.records...)
}

func (p *recordingPublisher) fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

// pinnedNow is the collector's clock in these tests.
//
// The helper below stamps events relative to it rather than to time.Now(): a
// suite that mixed the two passed only while the wall clock happened to be
// within the 24-hour skew window of the pinned instant, and then failed on a
// date with no code change at all. That is how it failed the first time it ran
// after 2026-12-08.
var pinnedNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func (p *recordingPublisher) recover() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = nil
}

// pageView builds a well-formed PageViewed envelope. The caller mutates the
// part under test; everything else must already be acceptable.
func pageView(id string) analytics.Envelope {
	payload, _ := json.Marshal(map[string]any{
		"page_view_id": id,
		"actor_key":    "client-supplied",
		"page_route":   "/goods",
		"consent":      true,
		"bot":          false,
	})
	return analytics.Envelope{
		EventID:          "evt-" + id,
		BusinessID:       id,
		IdempotencyKey:   id,
		DomainOwner:      analytics.OwnerCommerceTrade,
		Kind:             analytics.KindBehavior,
		Type:             "PageViewed",
		Version:          "v1",
		OccurredAt:       pinnedNow.Add(-time.Minute),
		Producer:         "behavior-collector",
		AggregateID:      id,
		AggregateVersion: "1",
		Payload:          payload,
	}
}

func newCollector(t *testing.T, publisher *recordingPublisher) *behaviorcollector.Collector {
	t.Helper()
	c, err := behaviorcollector.New(behaviorcollector.Config{
		Publisher: publisher,
		ActorSalt: []byte("test-salt"),
		Now:       func() time.Time { return pinnedNow },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// Fails if the collector trusts context.subject_id from the body. A client that
// names another subject would write behaviour attributed to a person who never
// performed it, and no downstream check could tell.
func TestCollectorRefusesABodySubject(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	batchWithBodySubject := []analytics.Envelope{pageView("pv-1")}
	batchWithBodySubject[0].Context = &analytics.Context{SubjectID: "someone-else"}

	_, err := collector.Collect(context.Background(), "verified-subject", batchWithBodySubject)
	if !errors.Is(err, behaviorcollector.ErrForeignSubject) {
		t.Fatalf("a body subject was not refused: %v", err)
	}
	if got := publisher.published(); len(got) != 0 {
		t.Fatalf("a refused batch reached Kafka: %d records", len(got))
	}
}

// Fails if consent is not required. Recording a subject who did not consent is
// not a data-quality bug; it is collection without a lawful basis.
func TestCollectorRefusesWithoutConsent(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	event := pageView("pv-1")
	event.Payload = mustPayload(t, map[string]any{
		"page_view_id": "pv-1", "actor_key": "x", "page_route": "/goods",
		"consent": false, "bot": false,
	})

	if _, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{event}); !errors.Is(err, behaviorcollector.ErrNoConsent) {
		t.Fatalf("an unconsented event was accepted: %v", err)
	}
	if got := publisher.published(); len(got) != 0 {
		t.Fatalf("an unconsented event reached Kafka: %d records", len(got))
	}
}

// Fails if an unknown type is accepted. A type outside the behaviour catalogue
// has no domain owner, so nobody is accountable for its payload — and a typo
// would silently create a new event family.
func TestCollectorRejectsAnUnknownType(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	event := pageView("pv-1")
	event.Type = "PageTeleported"

	if _, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{event}); !errors.Is(err, behaviorcollector.ErrUnknownType) {
		t.Fatalf("an unknown type was accepted: %v", err)
	}
}

// Fails if a fact is accepted at the behaviour entry. Payment and refund facts
// are written by their service's Outbox in the transaction that commits them;
// letting one in here would make the collector a second, unauditable writer.
func TestCollectorRejectsAFact(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	event := pageView("pv-1")
	event.Kind = analytics.KindFact

	if _, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{event}); !errors.Is(err, behaviorcollector.ErrNotBehavior) {
		t.Fatalf("a fact was accepted at the behaviour entry: %v", err)
	}
}

// Fails if the payload is an open map. A free-text field is how a raw URL with
// query, an email address or a message body ends up in an analytics table that
// nobody can delete from.
func TestCollectorRejectsAFreeTextField(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	event := pageView("pv-1")
	event.Payload = mustPayload(t, map[string]any{
		"page_view_id": "pv-1", "actor_key": "x", "page_route": "/goods",
		"consent": true, "bot": false, "raw_url": "https://shop/goods?token=abc",
	})

	if _, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{event}); !errors.Is(err, behaviorcollector.ErrForbiddenField) {
		t.Fatalf("a free-text field was accepted: %v", err)
	}
	if got := publisher.published(); len(got) != 0 {
		t.Fatalf("an event with PII reached Kafka: %d records", len(got))
	}
}

// Fails if a declared field is allowed to be missing. result_count is what
// makes a search observation usable; an event without it is a row that reports
// nothing.
func TestCollectorRejectsAMissingDeclaredField(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	event := pageView("pv-1")
	event.Type = "SearchPerformed"
	event.Payload = mustPayload(t, map[string]any{
		"search_id": "s-1", "actor_key": "x", "consent": true, "bot": false,
	})

	if _, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{event}); !errors.Is(err, behaviorcollector.ErrMissingField) {
		t.Fatalf("an event missing result_count was accepted: %v", err)
	}
}

func conversationMessageSent(observationID, conversationID string) analytics.Envelope {
	payload, _ := json.Marshal(map[string]any{
		"message_observation_id": observationID,
		"conversation_id":        conversationID,
		"actor_key":              "client-supplied",
		"consent":                true,
		"bot":                    false,
	})
	return analytics.Envelope{
		EventID:          "evt-" + observationID,
		BusinessID:       observationID,
		IdempotencyKey:   observationID,
		DomainOwner:      analytics.OwnerCommerceMessaging,
		Kind:             analytics.KindBehavior,
		Type:             "ConversationMessageSent",
		Version:          "v1",
		OccurredAt:       pinnedNow.Add(-time.Minute),
		Producer:         "behavior-collector",
		AggregateID:      conversationID,
		AggregateVersion: "1",
		Payload:          payload,
	}
}

// Fails if message-sent observations lose their conversation partition, or if
// a payload field outside the metadata allowlist is accepted. Message bodies
// stay in MySQL; the analytics stream carries only the observation metadata.
func TestConversationMessageSentIsMetadataOnlyAndPartitionedByConversation(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	event := conversationMessageSent("msg-obs-1", "conv-1")
	event.Context = &analytics.Context{SessionID: "session-1"}
	accepted, err := collector.Collect(context.Background(), "subject-1",
		[]analytics.Envelope{event})
	if err != nil {
		t.Fatalf("Collect metadata observation: %v", err)
	}
	if accepted.Accepted != 1 {
		t.Fatalf("accepted = %+v, want one", accepted)
	}
	records := publisher.published()
	if len(records) != 1 {
		t.Fatalf("published %d records, want 1", len(records))
	}
	if records[0].Key != "conv-1" {
		t.Fatalf("partition key = %q, want conversation id", records[0].Key)
	}
	envelope, err := analytics.Decode(records[0].Value)
	if err != nil {
		t.Fatalf("decode published envelope: %v", err)
	}
	if envelope.Type != "ConversationMessageSent" ||
		envelope.DomainOwner != analytics.OwnerCommerceMessaging {
		t.Fatalf("envelope type/owner = %s/%s", envelope.Type, envelope.DomainOwner)
	}
	var payload map[string]any
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if payload["message_observation_id"] != "msg-obs-1" || payload["conversation_id"] != "conv-1" {
		t.Fatalf("payload anchors changed: %v", payload)
	}
	for _, forbidden := range []string{"body", "text", "message_text", "attachment_url"} {
		if _, ok := payload[forbidden]; ok {
			t.Fatalf("payload carries content field %q", forbidden)
		}
	}

	withBody := conversationMessageSent("msg-obs-2", "conv-2")
	withBody.Payload = mustPayload(t, map[string]any{
		"message_observation_id": "msg-obs-2",
		"conversation_id":        "conv-2",
		"actor_key":              "x",
		"consent":                true,
		"bot":                    false,
		"body":                   "private message text",
	})
	if _, err := collector.Collect(context.Background(), "subject-1",
		[]analytics.Envelope{withBody}); !errors.Is(err, behaviorcollector.ErrForbiddenField) {
		t.Fatalf("message body was accepted: %v", err)
	}
	if got := publisher.published(); len(got) != 1 {
		t.Fatalf("a message body reached Kafka: %d records", len(got))
	}
}

// Fails if a bot event is published. Machine traffic is not behaviour; it
// inflates every funnel metric it touches and cannot be removed later.
func TestCollectorDropsABotEvent(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	event := pageView("pv-1")
	event.Payload = mustPayload(t, map[string]any{
		"page_view_id": "pv-1", "actor_key": "x", "page_route": "/goods",
		"consent": true, "bot": true,
	})

	accepted, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{event})
	if err != nil {
		t.Fatalf("a bot event failed the batch: %v", err)
	}
	if accepted.BotFiltered != 1 || accepted.Accepted != 0 {
		t.Fatalf("bot event counts = %+v, want one filtered and none accepted", accepted)
	}
	if got := publisher.published(); len(got) != 0 {
		t.Fatalf("a bot event reached Kafka: %d records", len(got))
	}
}

// Fails if the body's actor_key reaches Kafka. actor_key is the consent-scoped
// pseudonym the collector derives; a client that supplies one could join
// another person's history or break the join entirely.
func TestCollectorDerivesTheActorKeyFromTheVerifiedSubject(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	if _, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{pageView("pv-1")}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	records := publisher.published()
	if len(records) != 1 {
		t.Fatalf("published %d records, want 1", len(records))
	}
	envelope, err := analytics.Decode(records[0].Value)
	if err != nil {
		t.Fatalf("published envelope does not decode: %v", err)
	}
	var payload struct {
		ActorKey string `json:"actor_key"`
	}
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if payload.ActorKey == "client-supplied" || payload.ActorKey == "" {
		t.Fatalf("actor_key was not derived: %q", payload.ActorKey)
	}
	if envelope.Context == nil || envelope.Context.SubjectID != "subject-1" {
		t.Fatalf("verified subject was not stamped: %+v", envelope.Context)
	}

	// Same subject, same key: the pseudonym is what joins one person's events.
	other := newCollector(t, publisher)
	if _, err := other.Collect(context.Background(), "subject-1", []analytics.Envelope{pageView("pv-2")}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	second, _ := analytics.Decode(publisher.published()[1].Value)
	var otherPayload struct {
		ActorKey string `json:"actor_key"`
	}
	_ = json.Unmarshal(second.Payload, &otherPayload)
	if otherPayload.ActorKey != payload.ActorKey {
		t.Fatalf("the same subject produced two actor keys: %q vs %q", payload.ActorKey, otherPayload.ActorKey)
	}

	// A different subject must not collide with it.
	if _, err := other.Collect(context.Background(), "subject-2", []analytics.Envelope{pageView("pv-3")}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	third, _ := analytics.Decode(publisher.published()[2].Value)
	var thirdPayload struct {
		ActorKey string `json:"actor_key"`
	}
	_ = json.Unmarshal(third.Payload, &thirdPayload)
	if thirdPayload.ActorKey == payload.ActorKey {
		t.Fatalf("two subjects share an actor key: %q", payload.ActorKey)
	}
}

// Fails if the same event_id is published twice. A retried batch is normal; two
// identical rows in ClickHouse is not, and the sink cannot tell them apart.
func TestCollectorDedupesAnEventIdWithinTheBatch(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	batch := []analytics.Envelope{pageView("pv-1"), pageView("pv-1"), pageView("pv-2")}
	accepted, err := collector.Collect(context.Background(), "subject-1", batch)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if accepted.Accepted != 2 || accepted.Duplicates != 1 {
		t.Fatalf("counts = %+v, want 2 accepted and 1 duplicate", accepted)
	}
	if got := publisher.published(); len(got) != 2 {
		t.Fatalf("published %d records, want 2", len(got))
	}
}

// Fails if the batch bound is not enforced. An unbounded batch is an unbounded
// allocation driven by an unauthenticated-shaped request.
func TestCollectorRejectsAnOversizedBatch(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	batch := make([]analytics.Envelope, 0, behaviorcollector.MaxEvents+1)
	for i := 0; i <= behaviorcollector.MaxEvents; i++ {
		batch = append(batch, pageView("pv-"+itoa(i)))
	}
	if _, err := collector.Collect(context.Background(), "subject-1", batch); !errors.Is(err, behaviorcollector.ErrBatchTooLarge) {
		t.Fatalf("an oversized batch was accepted: %v", err)
	}
	if got := publisher.published(); len(got) != 0 {
		t.Fatalf("an oversized batch reached Kafka: %d records", len(got))
	}
}

// Fails if a clock-skewed event is published. A client clock years ahead lands
// in a partition no window will ever read, and a date far in the past reopens a
// cohort that was already reported.
func TestCollectorRejectsClockSkew(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)

	for name, occurred := range map[string]time.Time{
		"a year ahead": time.Date(2027, 12, 7, 10, 0, 0, 0, time.UTC),
		"a week back":  time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
	} {
		event := pageView("pv-" + name)
		event.OccurredAt = occurred
		if _, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{event}); !errors.Is(err, behaviorcollector.ErrClockSkew) {
			t.Fatalf("%s was accepted: %v", name, err)
		}
	}
}

// Fails if a Kafka outage fails the caller or grows memory without bound. The
// browser must not learn about analytics outages, and the process must not die
// of one: the buffer is bounded and overflow is dropped and counted.
func TestCollectorBuffersWhileKafkaIsDownAndDropsBeyondTheBound(t *testing.T) {
	publisher := &recordingPublisher{}
	publisher.fail(errors.New("broker unavailable"))
	collector, err := behaviorcollector.New(behaviorcollector.Config{
		Publisher: publisher,
		ActorSalt: []byte("test-salt"),
		Now:       func() time.Time { return pinnedNow },
		Buffer:    2,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	accepted, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{pageView("pv-1")})
	if err != nil {
		t.Fatalf("a Kafka outage failed the caller: %v", err)
	}
	if accepted.Buffered != 1 || accepted.Dropped != 0 {
		t.Fatalf("counts = %+v, want one buffered", accepted)
	}

	// The buffer holds two; the next two batches overflow it. The caller still
	// succeeds, and the overflow is visible as Dropped.
	for _, id := range []string{"pv-2", "pv-3", "pv-4"} {
		if _, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{pageView(id)}); err != nil {
			t.Fatalf("overflow failed the caller: %v", err)
		}
	}

	// Kafka returns: the next call flushes what was buffered, in order, and
	// publishes its own events after them. The buffer keeps the newest events
	// when it overflows, so pv-1 and pv-2 were the ones dropped.
	publisher.recover()
	accepted, err = collector.Collect(context.Background(), "subject-1", []analytics.Envelope{pageView("pv-5")})
	if err != nil {
		t.Fatalf("Collect after recovery: %v", err)
	}
	if accepted.Buffered != 0 {
		t.Fatalf("counts after recovery = %+v, want nothing buffered", accepted)
	}
	records := publisher.published()
	if len(records) != 3 {
		t.Fatalf("published %d records after recovery, want 3 (two buffered + one new)", len(records))
	}
	for i, want := range []string{"evt-pv-3", "evt-pv-4", "evt-pv-5"} {
		envelope, err := analytics.Decode(records[i].Value)
		if err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
		if envelope.EventID != want {
			t.Fatalf("record %d is %s, want %s (buffer must drain in order before new events)", i, envelope.EventID, want)
		}
	}
}

// Fails if New accepts a configuration that cannot produce a safe pseudonym.
// An empty salt makes actor_key a plain hash of the subject id — reversible by
// anyone holding the subject list.
func TestNewRequiresAnActorSalt(t *testing.T) {
	if _, err := behaviorcollector.New(behaviorcollector.Config{Publisher: &recordingPublisher{}}); err == nil {
		t.Fatal("New accepted an empty actor salt")
	}
}

func mustPayload(t *testing.T, fields map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return raw
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// ---------------------------------------------------------------------------
// HTTP 表面：POST /v1/events:batch
// ---------------------------------------------------------------------------

// Fails if the endpoint is reachable without a verified principal. The body
// cannot supply identity, so an unauthenticated caller must never reach the
// collector at all.
func TestHandlerRefusesAnUnauthenticatedCall(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)
	handler := behaviorcollector.HTTPHandler(collector, behaviorcollector.HTTPConfig{
		// Verifier absent on purpose: with no verifier there is no verified
		// principal, and the handler must fail closed rather than trust a body.
	})

	body, _ := json.Marshal(map[string]any{"events": []analytics.Envelope{pageView("pv-1")}})
	req := httptest.NewRequest(http.MethodPost, "/v1/events:batch", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated call = %d, want 401: %s", rec.Code, rec.Body.String())
	}
	if got := publisher.published(); len(got) != 0 {
		t.Fatalf("an unauthenticated call reached Kafka: %d records", len(got))
	}
}

// Fails if the handler lets a body-supplied subject through. The handler is
// where a forged subject would first meet the collector, so it is tested here
// end to end rather than only at the collector API.
func TestHandlerRefusesABodySubjectEndToEnd(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)
	handler := behaviorcollector.HTTPHandler(collector, behaviorcollector.HTTPConfig{
		Verifier: fixedVerifier{subject: "verified-subject"},
	})

	event := pageView("pv-1")
	event.Context = &analytics.Context{SubjectID: "someone-else"}
	body, _ := json.Marshal(map[string]any{"events": []analytics.Envelope{event}})
	req := httptest.NewRequest(http.MethodPost, "/v1/events:batch", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer good")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("forged subject = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if got := publisher.published(); len(got) != 0 {
		t.Fatalf("a forged subject reached Kafka: %d records", len(got))
	}
}

// Fails if the handler echoes a client clock as the arrival time. server_received_at
// is the only time the collector can defend, so it must come from the server.
func TestHandlerStampsTheServerReceivedTime(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)
	handler := behaviorcollector.HTTPHandler(collector, behaviorcollector.HTTPConfig{
		Verifier: fixedVerifier{subject: "subject-1"},
		Now:      func() time.Time { return pinnedNow },
	})

	body, _ := json.Marshal(map[string]any{
		"events":             []analytics.Envelope{pageView("pv-1")},
		"server_received_at": "1999-01-01T00:00:00Z",
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/events:batch", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer good")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("valid batch = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var response struct {
		Accepted         int    `json:"accepted"`
		ServerReceivedAt string `json:"server_received_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("response: %v", err)
	}
	if response.Accepted != 1 {
		t.Fatalf("accepted = %d, want 1", response.Accepted)
	}
	if response.ServerReceivedAt != "2026-12-07T10:00:00Z" {
		t.Fatalf("server_received_at = %q, want the server clock", response.ServerReceivedAt)
	}
}

// Fails if a Kafka outage turns into a client-visible failure. The browser must
// never learn that analytics is down; the event is buffered and the caller gets
// an accepted count with the drop count so the loss is visible to operators.
func TestHandlerAnswersWhenKafkaIsDown(t *testing.T) {
	publisher := &recordingPublisher{}
	publisher.fail(errors.New("broker unavailable"))
	collector := newCollector(t, publisher)
	handler := behaviorcollector.HTTPHandler(collector, behaviorcollector.HTTPConfig{
		Verifier: fixedVerifier{subject: "subject-1"},
	})

	body, _ := json.Marshal(map[string]any{"events": []analytics.Envelope{pageView("pv-1")}})
	req := httptest.NewRequest(http.MethodPost, "/v1/events:batch", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer good")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("Kafka outage = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var response struct {
		Buffered int `json:"buffered"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &response)
	if response.Buffered != 1 {
		t.Fatalf("buffered = %d, want 1", response.Buffered)
	}
}

// fails if an oversized batch is not refused with its own status. 413 tells the
// client to split; a 400 would not say what to change.
func TestHandlerRejectsAnOversizedBatch(t *testing.T) {
	publisher := &recordingPublisher{}
	collector := newCollector(t, publisher)
	handler := behaviorcollector.HTTPHandler(collector, behaviorcollector.HTTPConfig{
		Verifier: fixedVerifier{subject: "subject-1"},
	})

	batch := make([]analytics.Envelope, 0, behaviorcollector.MaxEvents+1)
	for i := 0; i <= behaviorcollector.MaxEvents; i++ {
		batch = append(batch, pageView("pv-"+itoa(i)))
	}
	body, _ := json.Marshal(map[string]any{"events": batch})
	req := httptest.NewRequest(http.MethodPost, "/v1/events:batch", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer good")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized batch = %d, want 413: %s", rec.Code, rec.Body.String())
	}
}

// fixedVerifier is a stand-in for authcontext.Verifier: it accepts one token and
// returns one verified subject, which is all the handler needs from it.
type fixedVerifier struct{ subject string }

func (v fixedVerifier) Verify(_ context.Context, token string) (behaviorcollector.Principal, error) {
	if token != "good" {
		return behaviorcollector.Principal{}, errors.New("bad token")
	}
	return behaviorcollector.Principal{SubjectID: v.subject}, nil
}

// Fails if a dropped event is counted in the response but not on the series the
// alert reads. The alert is "behavior collector is dropping events"; without
// this counter it would read a metric that does not exist and never fire, and a
// silent overflow would look like a healthy service.
func TestDroppedEventsReachTheMetricTheAlertReads(t *testing.T) {
	publisher := &recordingPublisher{}
	publisher.fail(errors.New("broker unavailable"))
	collector, err := behaviorcollector.New(behaviorcollector.Config{
		Publisher: publisher,
		ActorSalt: []byte("test-salt"),
		Now:       func() time.Time { return pinnedNow },
		Buffer:    1,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	before := metricValue(t, "behavior_collector_dropped_total")

	// Three events into a buffer of one: two overflow and are dropped.
	for _, id := range []string{"pv-1", "pv-2", "pv-3"} {
		if _, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{pageView(id)}); err != nil {
			t.Fatalf("overflow failed the caller: %v", err)
		}
	}

	if got := metricValue(t, "behavior_collector_dropped_total") - before; got != 2 {
		t.Fatalf("behavior_collector_dropped_total grew by %v, want 2", got)
	}
}

// metricValue reads a counter off the default registry.
func metricValue(t *testing.T, name string) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, family := range families {
		if family.GetName() == name && len(family.GetMetric()) > 0 {
			return family.GetMetric()[0].GetCounter().GetValue()
		}
	}
	t.Fatalf("%s is not registered: the alert that reads it would never fire", name)
	return 0
}

// blockingPublisher holds the first write until the test releases it, so a test
// can observe what a second request does while a broker write is in flight.
type blockingPublisher struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once

	mu      sync.Mutex
	records []kafka.Record
	err     error
}

func (p *blockingPublisher) PublishMany(ctx context.Context, records []kafka.Record) error {
	p.once.Do(func() { close(p.entered) })
	<-p.release
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	p.records = append(p.records, records...)
	return nil
}

func (p *blockingPublisher) published() []kafka.Record {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]kafka.Record(nil), p.records...)
}

// Fails if a request waits on another request's broker write.
//
// The collector's contract is that a Kafka outage never blocks the browser.
// kafka-go's writer retries for up to tens of seconds; if the collector holds
// its lock across that call, every concurrent request queues behind it and
// each one waits out the HTTP write timeout instead of buffering and returning
// at once. This test holds one write open and requires the next request to
// return promptly with its batch buffered.
func TestCollectorDoesNotMakeOneRequestWaitOnAnothersKafkaWrite(t *testing.T) {
	publisher := &blockingPublisher{entered: make(chan struct{}), release: make(chan struct{})}
	collector, err := behaviorcollector.New(behaviorcollector.Config{
		Publisher: publisher,
		ActorSalt: []byte("test-salt"),
		Now:       func() time.Time { return pinnedNow },
		Buffer:    4,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	first := make(chan error, 1)
	go func() {
		_, err := collector.Collect(context.Background(), "subject-1", []analytics.Envelope{pageView("pv-1")})
		first <- err
	}()
	<-publisher.entered

	done := make(chan struct{})
	var second behaviorcollector.Accepted
	var secondErr error
	go func() {
		second, secondErr = collector.Collect(context.Background(), "subject-1", []analytics.Envelope{pageView("pv-2")})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a second request blocked behind another request's Kafka write")
	}
	if secondErr != nil {
		t.Fatalf("the second request failed: %v", secondErr)
	}
	if second.Buffered != 1 {
		t.Fatalf("second request counts = %+v, want its batch buffered behind the write", second)
	}

	close(publisher.release)
	if err := <-first; err != nil {
		t.Fatalf("the first request failed: %v", err)
	}
}
