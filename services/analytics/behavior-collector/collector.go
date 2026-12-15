// Package behaviorcollector 是浏览器行为进入 Kafka 的唯一入口。
//
// 浏览器不直连 Kafka。Collector 在写入前做五件事，缺任何一件，下游都会收到
// 一条无法纠正的记录：
//   - 主体只来自已验证 token。请求体里的 subject_id 不是身份，只是一次伪造；
//   - Consent 是写入前提，不是字段。没有同意就不采集，而不是采集后标注；
//   - 只接受行为目录里声明的 type 和字段。未声明的字段（自由文本、原始 URL、
//     邮箱、token）是拒绝，不是忽略——忽略等于默默把 PII 写进分析库；
//   - actor_key 由 Collector 从已验证主体派生，客户端给的值一律丢弃；
//   - 低价值行为可以在有界缓冲溢出时丢弃并计数；Kafka 故障不阻断浏览器。
//
// 支付、退款等事实不经过这里：它们由各自服务的 Outbox 在提交事务里写，
// Collector 接受一条事实就等于制造了第二个、无法审计的写入者。
package behaviorcollector

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/frostloom/my-market/pkg/analytics"
	"github.com/frostloom/my-market/pkg/kafka"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// droppedEvents counts events lost to a bounded-buffer overflow.
//
// It exists because an alert reads it: the Collector reports drops in its HTTP
// response, but nothing scrapes a response body. Without a series the alert
// "behavior collector is dropping events" would read a metric that does not
// exist and never fire, and a silent drop would look like a healthy service.
var droppedEvents = promauto.NewCounter(prometheus.CounterOpts{
	Name: "behavior_collector_dropped_total",
	Help: "行为事件因有界缓冲溢出被丢弃的总数",
})

// MaxEvents 是一个批次最多携带的事件数。
const MaxEvents = 100

// ClockSkew 是 occurred_at 允许的最大偏差。超出的事件不写：客户端时钟超前
// 的事件落进一个永远不会被窗口读到的分区，超前的过去会重开已出报表的 cohort。
const ClockSkew = 24 * time.Hour

var (
	ErrForeignSubject = errors.New("behavior collector: the batch names a subject other than the verified one")
	ErrNoConsent      = errors.New("behavior collector: the subject has not consented")
	ErrUnknownType    = errors.New("behavior collector: the event type is not a declared behaviour")
	ErrNotBehavior    = errors.New("behavior collector: only behaviour events are collected here")
	ErrForbiddenField = errors.New("behavior collector: the payload carries an undeclared field")
	ErrMissingField   = errors.New("behavior collector: the payload omits a declared field")
	ErrBatchTooLarge  = errors.New("behavior collector: the batch exceeds the contract maximum")
	ErrClockSkew      = errors.New("behavior collector: occurred_at is outside the accepted clock skew")
)

// Publisher is the Kafka write end. It is an interface so the collector can be
// tested without a broker and so a deployment can swap the producer.
type Publisher interface {
	PublishMany(ctx context.Context, records []kafka.Record) error
}

// Config is everything the collector needs. New refuses a config that could
// produce an unsafe pseudonym or a non-deterministic clock.
type Config struct {
	Publisher Publisher
	// ActorSalt is the secret that makes actor_key unlinkable outside this
	// deployment. An empty salt makes actor_key a plain hash of the subject id,
	// reversible by anyone holding the subject list.
	ActorSalt []byte
	Now       func() time.Time
	// Buffer bounds how many events may wait while Kafka is unavailable.
	// Zero means DefaultBuffer.
	Buffer int
}

// DefaultBuffer is the in-memory bound when Config.Buffer is zero. It is small
// on purpose: analytics is best-effort, and a large buffer only delays the
// moment memory runs out.
const DefaultBuffer = 4096

// Accepted is what one Collect call did, so a caller can report it.
type Accepted struct {
	Accepted    int
	Duplicates  int
	BotFiltered int
	Buffered    int
	Dropped     int
}

// Collector validates, stamps and publishes behaviour events.
type Collector struct {
	publisher Publisher
	salt      []byte
	now       func() time.Time
	buffer    int

	mu      sync.Mutex
	pending []kafka.Record
	// publishing is true while one broker write is in flight. A second request
	// must not wait behind it: kafka-go retries for tens of seconds, so waiting
	// would hold every caller past the HTTP write timeout instead of buffering
	// and returning at once. Only one write runs at a time, which keeps the
	// buffer's order.
	publishing bool
}

// New builds a collector. It fails closed on a config that cannot be safe.
func New(cfg Config) (*Collector, error) {
	if cfg.Publisher == nil {
		return nil, errors.New("behavior collector: a publisher is required")
	}
	if len(cfg.ActorSalt) == 0 {
		return nil, errors.New("behavior collector: an actor salt is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	buffer := cfg.Buffer
	if buffer == 0 {
		buffer = DefaultBuffer
	}
	if buffer < 0 {
		return nil, errors.New("behavior collector: the buffer bound must not be negative")
	}
	return &Collector{publisher: cfg.Publisher, salt: append([]byte(nil), cfg.ActorSalt...), now: now, buffer: buffer}, nil
}

// Collect validates one batch against the verified subject and publishes it.
//
// The whole batch is rejected if any event in it is invalid. A partially
// accepted batch would make the client's retry ambiguous: it cannot tell which
// events landed, and the ones that did would be deduplicated only by event_id.
func (c *Collector) Collect(ctx context.Context, subjectID string, batch []analytics.Envelope) (Accepted, error) {
	var out Accepted
	if len(batch) == 0 {
		return out, nil
	}
	if len(batch) > MaxEvents {
		return out, ErrBatchTooLarge
	}
	if strings.TrimSpace(subjectID) == "" {
		return out, ErrForeignSubject
	}

	seen := make(map[string]struct{}, len(batch))
	records := make([]kafka.Record, 0, len(batch))
	now := c.now()
	for i, event := range batch {
		if err := event.Validate(); err != nil {
			return Accepted{}, err
		}
		if event.Kind != analytics.KindBehavior {
			return Accepted{}, fmt.Errorf("%w: %s is a %s", ErrNotBehavior, event.Type, event.Kind)
		}
		declaration, ok := catalog[event.Type]
		if !ok || declaration.owner != event.DomainOwner {
			return Accepted{}, fmt.Errorf("%w: %s", ErrUnknownType, event.Type)
		}
		if event.Context != nil && event.Context.SubjectID != "" && event.Context.SubjectID != subjectID {
			return Accepted{}, fmt.Errorf("%w: body=%q verified=%q", ErrForeignSubject, event.Context.SubjectID, subjectID)
		}
		payload, err := decodePayload(event.Payload)
		if err != nil {
			return Accepted{}, fmt.Errorf("event %d: %w", i, err)
		}
		if !declaration.hasEveryField(payload) {
			return Accepted{}, fmt.Errorf("%w: %s", ErrMissingField, event.Type)
		}
		if extra := declaration.undeclared(payload); extra != "" {
			return Accepted{}, fmt.Errorf("%w: %q", ErrForbiddenField, extra)
		}
		if consent, _ := payload["consent"].(bool); !consent {
			return Accepted{}, fmt.Errorf("%w: %s", ErrNoConsent, event.Type)
		}
		if bot, _ := payload["bot"].(bool); bot {
			out.BotFiltered++
			continue
		}
		if skew := now.Sub(event.OccurredAt); skew > ClockSkew || skew < -ClockSkew {
			return Accepted{}, fmt.Errorf("%w: %s", ErrClockSkew, event.OccurredAt.Format(time.RFC3339))
		}
		if _, duplicate := seen[event.EventID]; duplicate {
			out.Duplicates++
			continue
		}
		seen[event.EventID] = struct{}{}

		stamped, err := c.stamp(subjectID, event, payload)
		if err != nil {
			return Accepted{}, err
		}
		records = append(records, kafka.Record{Key: partitionKey(stamped, subjectID), Value: stamped})
	}

	if len(records) == 0 {
		return out, nil
	}
	return c.publish(ctx, records, out)
}

// publish writes the batch, or buffers it if Kafka is unavailable.
//
// A previous outage's buffer is drained first and in order: an event that was
// accepted earlier must not appear after one accepted later, or the funnel
// ordering the analysis relies on is wrong for exactly the window of the outage.
func (c *Collector) publish(ctx context.Context, records []kafka.Record, out Accepted) (Accepted, error) {
	for {
		c.mu.Lock()
		if c.publishing {
			// A write is in flight. Buffer behind it and return: a request must
			// never wait on another request's broker call. The batch is kept
			// newest-last and bounded; the in-flight write's caller drains it.
			c.bufferLocked(append(c.pending, records...), &out)
			c.mu.Unlock()
			return out, nil
		}
		c.publishing = true
		all := append(c.pending, records...)
		c.pending = nil
		c.mu.Unlock()

		err := c.publisher.PublishMany(ctx, all)

		c.mu.Lock()
		c.publishing = false
		if err != nil {
			c.bufferLocked(all, &out)
			c.mu.Unlock()
			return out, nil
		}
		out.Accepted += len(records)
		// Another request may have buffered while this write was in flight.
		// Flush it now, in order, rather than leaving it for a later call that
		// may never come.
		waiting := len(c.pending)
		c.mu.Unlock()
		if waiting == 0 {
			return out, nil
		}
		records, out.Buffered = nil, 0
	}
}

// bufferLocked keeps as much of all as the bound allows, newest last, and
// counts what it drops. Overflow is dropped rather than rejected: the browser
// is told nothing, and memory stays bounded through an arbitrarily long outage.
// The caller holds c.mu.
func (c *Collector) bufferLocked(all []kafka.Record, out *Accepted) {
	keep := all
	if len(keep) > c.buffer {
		out.Dropped += len(keep) - c.buffer
		droppedEvents.Add(float64(len(keep) - c.buffer))
		keep = keep[len(keep)-c.buffer:]
	}
	c.pending = append([]kafka.Record(nil), keep...)
	out.Buffered = len(keep)
}

// stamp returns the wire bytes for one event: verified subject, derived actor
// key, and a canonical payload containing only the declared fields.
func (c *Collector) stamp(subjectID string, event analytics.Envelope, payload map[string]any) ([]byte, error) {
	declaration := catalog[event.Type]
	canonical := make(map[string]any, len(payload))
	for field := range payload {
		canonical[field] = payload[field]
	}
	canonical["actor_key"] = c.actorKey(subjectID)
	canonical["consent"] = true

	rawPayload, err := json.Marshal(canonical)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}
	event.Payload = rawPayload
	if event.Context == nil {
		event.Context = &analytics.Context{}
	}
	event.Context.SubjectID = subjectID
	if event.Context.SessionID == "" {
		// The session is client-supplied but not authority; it only correlates
		// events from one visit and cannot name another person.
		if session, ok := payload["session_id"].(string); ok {
			event.Context.SessionID = session
		}
	}
	event.Producer = "behavior-collector"

	encoded, err := json.Marshal(event)
	if err != nil {
		return nil, fmt.Errorf("marshal envelope: %w", err)
	}
	_ = declaration
	return encoded, nil
}

// actorKey is HMAC(salt, subject). It is stable for one person and useless
// outside this deployment: without the salt it cannot be reversed, and with it
// two deployments still do not share keys.
func (c *Collector) actorKey(subjectID string) string {
	mac := hmac.New(sha256.New, c.salt)
	mac.Write([]byte(subjectID))
	return "ak_" + hex.EncodeToString(mac.Sum(nil))[:32]
}

// partitionKey keeps one subject's events in one partition, so a consumer sees
// one person's behaviour in order. conversation_id-keyed events use their own
// key: a conversation belongs to one subject, and the message order matters
// more than the cross-conversation order.
func partitionKey(encoded []byte, subjectID string) string {
	event, err := analytics.Decode(encoded)
	if err == nil {
		var payload struct {
			ConversationID string `json:"conversation_id"`
		}
		if json.Unmarshal(event.Payload, &payload) == nil && payload.ConversationID != "" {
			return payload.ConversationID
		}
		if event.Context != nil && event.Context.SessionID != "" {
			return event.Context.SessionID
		}
	}
	return subjectID
}

func decodePayload(raw json.RawMessage) (map[string]any, error) {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("payload must be a JSON object: %w", err)
	}
	if payload == nil {
		return nil, errors.New("payload must be a JSON object")
	}
	return payload, nil
}

// declaration is one catalogue entry: who owns the type and which payload
// fields it declares. Only declared fields may appear, and every required one
// must.
type declaration struct {
	owner    analytics.DomainOwner
	required []string
	optional []string
}

func (d declaration) hasEveryField(payload map[string]any) bool {
	for _, field := range d.required {
		if _, ok := payload[field]; !ok {
			return false
		}
	}
	return true
}

// undeclared returns the first payload field the catalogue does not declare,
// in sorted order so the rejection is deterministic.
func (d declaration) undeclared(payload map[string]any) string {
	allowed := make(map[string]struct{}, len(d.required)+len(d.optional)+1)
	for _, field := range append(append([]string{}, d.required...), d.optional...) {
		allowed[field] = struct{}{}
	}
	// The collector overwrites actor_key and consent, and reads bot to filter;
	// all three are declared even when the client does not send them.
	allowed["actor_key"] = struct{}{}
	allowed["consent"] = struct{}{}
	allowed["bot"] = struct{}{}
	var extra []string
	for field := range payload {
		if _, ok := allowed[field]; !ok {
			extra = append(extra, field)
		}
	}
	sort.Strings(extra)
	if len(extra) == 0 {
		return ""
	}
	return extra[0]
}
