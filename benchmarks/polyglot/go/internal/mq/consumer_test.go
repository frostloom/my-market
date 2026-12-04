package mq_test

// RED first: the consumer must apply exactly one effect per event_id, and an
// ACK failure must lead to a redelivery that still applies one effect. The
// broker is a fake so the test controls delivery and ACK outcomes; the
// invariant under test is the consumer's, not the broker's.

import (
	"context"
	"errors"
	"sync"
	"testing"

	benchv1 "github.com/frostloom/my-market/benchmarks/polyglot/gen"
	"github.com/frostloom/my-market/benchmarks/polyglot/go/internal/mq"
)

// fakeBroker hands out messages in order and records ACK calls. Setting ackFail
// makes the next ACK fail, which is how the redelivery test is driven.
type fakeBroker struct {
	mu      sync.Mutex
	pending []*benchv1.Envelope
	acked   []string
	ackFail int
}

func (b *fakeBroker) Receive(_ context.Context, max int) ([]*benchv1.Envelope, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) == 0 {
		return nil, nil
	}
	n := max
	if n > len(b.pending) {
		n = len(b.pending)
	}
	out := b.pending[:n]
	b.pending = b.pending[n:]
	return out, nil
}

func (b *fakeBroker) Ack(_ context.Context, env *benchv1.Envelope) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ackFail > 0 {
		b.ackFail--
		// An ACK failure means the message stays visible and is redelivered.
		b.pending = append(b.pending, env)
		return errors.New("ack failed")
	}
	b.acked = append(b.acked, env.GetEventId())
	return nil
}

// memDedup is the idempotency store the consumer uses to decide whether an
// event was already applied. The real adapter backs it with a unique-key table;
// the test backs it with a map. Either way the contract is the same: MarkIfNew
// returns true exactly once per event id.
type memDedup struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (d *memDedup) MarkIfNew(_ context.Context, eventID string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	if d.seen[eventID] {
		return false, nil
	}
	d.seen[eventID] = true
	return true, nil
}

// countingEffect records one application per event_id and detects a duplicate
// effect, which is exactly what the mq_consume precondition forbids.
type countingEffect struct {
	mu     sync.Mutex
	counts map[string]int
}

func (e *countingEffect) Apply(_ context.Context, env *benchv1.Envelope) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.counts == nil {
		e.counts = map[string]int{}
	}
	e.counts[env.GetEventId()]++
	return nil
}

func (e *countingEffect) applied(id string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.counts[id]
}

func envelope(id string) *benchv1.Envelope {
	return &benchv1.Envelope{EventId: id, EventType: "bench.effect", SchemaVersion: 1, AggregateId: "agg", AggregateVersion: 1}
}

func TestConsumerAppliesOneEffectPerEvent(t *testing.T) {
	broker := &fakeBroker{pending: []*benchv1.Envelope{envelope("e1"), envelope("e2")}}
	effect := &countingEffect{}
	c := mq.NewConsumer(broker, &memDedup{}, effect)

	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if effect.applied("e1") != 1 || effect.applied("e2") != 1 {
		t.Fatalf("effects = e1:%d e2:%d, want 1 each", effect.applied("e1"), effect.applied("e2"))
	}
	if len(broker.acked) != 2 {
		t.Fatalf("acked = %v, want both", broker.acked)
	}
}

// TestConsumerRedeliveryIsStillOneEffect drives one ACK failure: the message is
// redelivered, and the second pass must not apply a second effect.
func TestConsumerRedeliveryIsStillOneEffect(t *testing.T) {
	broker := &fakeBroker{pending: []*benchv1.Envelope{envelope("e1")}, ackFail: 1}
	effect := &countingEffect{}
	c := mq.NewConsumer(broker, &memDedup{}, effect)

	// First pass: effect applied, ACK fails, message returns to the queue.
	if err := c.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce hid the ACK failure")
	}
	// Second pass: redelivery. The idempotent effect must not double-apply.
	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatalf("redelivery RunOnce: %v", err)
	}
	if got := effect.applied("e1"); got != 1 {
		t.Fatalf("redelivery applied %d effects, want 1", got)
	}
	if len(broker.acked) != 1 {
		t.Fatalf("acked = %v, want the redelivery only", broker.acked)
	}
}

// TestConsumerDoesNotAckBeforeEffect proves a failing effect leaves the message
// unacked, so it can be retried rather than lost.
func TestConsumerDoesNotAckBeforeEffect(t *testing.T) {
	broker := &fakeBroker{pending: []*benchv1.Envelope{envelope("e1")}}
	failing := &failingEffect{}
	c := mq.NewConsumer(broker, &memDedup{}, failing)

	if err := c.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce hid the effect failure")
	}
	if len(broker.acked) != 0 {
		t.Fatalf("acked %v before the effect committed", broker.acked)
	}
}

type failingEffect struct{}

func (f *failingEffect) Apply(context.Context, *benchv1.Envelope) error {
	return errors.New("effect failed")
}
