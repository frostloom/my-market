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
//
// It also models the broker's visibility timeout, which is what makes a failed
// effect recoverable: a message that is received and not ACKed returns to the
// queue, and the next Receive hands it out again. Without that the fake would
// silently drop events the real broker redelivers.
type fakeBroker struct {
	mu      sync.Mutex
	pending []*benchv1.Envelope
	acked   []string
	ackFail int
	// inFlight holds messages handed out but not yet ACKed; they rejoin pending
	// at the start of the next Receive, like an expired visibility timeout.
	inFlight []*benchv1.Envelope
}

func (b *fakeBroker) Receive(_ context.Context, max int) ([]*benchv1.Envelope, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = append(b.pending, b.inFlight...)
	b.inFlight = nil
	if len(b.pending) == 0 {
		return nil, nil
	}
	n := max
	if n > len(b.pending) {
		n = len(b.pending)
	}
	out := b.pending[:n]
	b.pending = b.pending[n:]
	b.inFlight = append(b.inFlight, out...)
	return out, nil
}

func (b *fakeBroker) Ack(_ context.Context, env *benchv1.Envelope) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ackFail > 0 {
		b.ackFail--
		// An ACK failure means the message stays visible and is redelivered.
		return errors.New("ack failed")
	}
	for i, m := range b.inFlight {
		if m.GetEventId() == env.GetEventId() {
			b.inFlight = append(b.inFlight[:i], b.inFlight[i+1:]...)
			break
		}
	}
	b.acked = append(b.acked, env.GetEventId())
	return nil
}

// memStore is both halves of the real implementation: a read that says whether
// an event's effect already committed, and the effect itself, which records it.
// The real adapter backs both with one table keyed by event_id, so the two
// cannot disagree.
type memStore struct {
	mu      sync.Mutex
	applied map[string]bool
	counts  map[string]int
	// failNext makes the next Apply fail before recording anything, which is
	// how the "transient failure must not lose the event" case is driven.
	failNext int
}

func (s *memStore) AlreadyApplied(_ context.Context, eventID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applied[eventID], nil
}

func (s *memStore) Apply(_ context.Context, env *benchv1.Envelope) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext > 0 {
		s.failNext--
		return errors.New("apply failed")
	}
	if s.applied == nil {
		s.applied = map[string]bool{}
		s.counts = map[string]int{}
	}
	s.applied[env.GetEventId()] = true
	s.counts[env.GetEventId()]++
	return nil
}

func (s *memStore) appliedCount(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[id]
}

func envelope(id string) *benchv1.Envelope {
	return &benchv1.Envelope{EventId: id, EventType: "bench.effect", SchemaVersion: 1, AggregateId: "agg", AggregateVersion: 1}
}

func TestConsumerAppliesOneEffectPerEvent(t *testing.T) {
	broker := &fakeBroker{pending: []*benchv1.Envelope{envelope("e1"), envelope("e2")}}
	store := &memStore{}
	c := mq.NewConsumer(broker, store)

	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if store.appliedCount("e1") != 1 || store.appliedCount("e2") != 1 {
		t.Fatalf("effects = e1:%d e2:%d, want 1 each", store.appliedCount("e1"), store.appliedCount("e2"))
	}
	if len(broker.acked) != 2 {
		t.Fatalf("acked = %v, want both", broker.acked)
	}
}

// TestConsumerRedeliveryIsStillOneEffect drives one ACK failure: the message is
// redelivered, and the second pass must not apply a second effect.
func TestConsumerRedeliveryIsStillOneEffect(t *testing.T) {
	broker := &fakeBroker{pending: []*benchv1.Envelope{envelope("e1")}, ackFail: 1}
	store := &memStore{}
	c := mq.NewConsumer(broker, store)

	// First pass: effect applied, ACK fails, message returns to the queue.
	if err := c.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce hid the ACK failure")
	}
	// Second pass: redelivery. The idempotent effect must not double-apply.
	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatalf("redelivery RunOnce: %v", err)
	}
	if got := store.appliedCount("e1"); got != 1 {
		t.Fatalf("redelivery applied %d effects, want 1", got)
	}
	if len(broker.acked) != 1 {
		t.Fatalf("acked = %v, want the redelivery only", broker.acked)
	}
}

// TestConsumerRetriesEffectAfterTransientFailure is the case a claim-then-apply
// design gets wrong: the effect fails, the message is redelivered, and the
// event must still be applied. A dedup store that committed a "claim" before
// the effect would make the redelivery skip it, losing the event silently.
func TestConsumerRetriesEffectAfterTransientFailure(t *testing.T) {
	broker := &fakeBroker{pending: []*benchv1.Envelope{envelope("e1")}}
	store := &memStore{failNext: 1}
	c := mq.NewConsumer(broker, store)

	// First pass: the effect fails, so nothing is ACKed and nothing is recorded.
	if err := c.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce hid the effect failure")
	}
	if len(broker.acked) != 0 {
		t.Fatalf("acked %v after a failed effect", broker.acked)
	}
	// Second pass: the effect is retried and commits exactly once.
	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatalf("retry RunOnce: %v", err)
	}
	if got := store.appliedCount("e1"); got != 1 {
		t.Fatalf("event applied %d times after a transient failure, want 1", got)
	}
	if len(broker.acked) != 1 {
		t.Fatalf("acked = %v, want the retry only", broker.acked)
	}
}

// TestConsumerDoesNotAckBeforeEffect proves a failing effect leaves the message
// unacked, so it can be retried rather than lost.
func TestConsumerDoesNotAckBeforeEffect(t *testing.T) {
	broker := &fakeBroker{pending: []*benchv1.Envelope{envelope("e1")}}
	c := mq.NewConsumer(broker, failingStore{})

	if err := c.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce hid the effect failure")
	}
	if len(broker.acked) != 0 {
		t.Fatalf("acked %v before the effect committed", broker.acked)
	}
}

// TestConsumerSurvivesConcurrentRedelivery drives two consumers on the same
// batch. The store's idempotency, not the consumer's lock, is what keeps the
// effect at one — the real adapter relies on a unique key, and this is the
// shape of the race it must absorb.
func TestConsumerSurvivesConcurrentRedelivery(t *testing.T) {
	broker := &fakeBroker{pending: []*benchv1.Envelope{envelope("e1")}}
	store := &memStore{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := mq.NewConsumer(broker, store)
			_ = c.RunOnce(context.Background())
		}()
	}
	wg.Wait()
	if got := store.appliedCount("e1"); got != 1 {
		t.Fatalf("concurrent redelivery applied %d effects, want 1", got)
	}
}

// TestConsumerTrustsAlreadyApplied proves the consumer does not double-apply
// when the store reports an event committed, which is what makes the ACK-failure
// redelivery safe. If it applied anyway, the effect would run twice.
func TestConsumerTrustsAlreadyApplied(t *testing.T) {
	broker := &fakeBroker{pending: []*benchv1.Envelope{envelope("e1")}}
	store := &memStore{applied: map[string]bool{"e1": true}}
	c := mq.NewConsumer(broker, store)
	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if got := store.appliedCount("e1"); got != 0 {
		t.Fatalf("applied an already-committed event %d times", got)
	}
	if len(broker.acked) != 1 {
		t.Fatalf("did not ACK the already-committed event")
	}
}

// TestConsumerDoesNotAckWhenAlreadyAppliedErrors proves a store read failure
// leaves the message unACKed: the consumer cannot know whether to apply.
func TestConsumerDoesNotAckWhenAlreadyAppliedErrors(t *testing.T) {
	broker := &fakeBroker{pending: []*benchv1.Envelope{envelope("e1")}}
	c := mq.NewConsumer(broker, errStore{})
	if err := c.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce hid the store read failure")
	}
	if len(broker.acked) != 0 {
		t.Fatalf("ACKed after an unreadable store: %v", broker.acked)
	}
}

type errStore struct{}

func (errStore) AlreadyApplied(context.Context, string) (bool, error) {
	return false, errors.New("store unavailable")
}

func (errStore) Apply(context.Context, *benchv1.Envelope) error { return nil }

// failingStore is a store whose effect always fails and which never records
// anything, so AlreadyApplied stays false.
type failingStore struct{}

func (failingStore) AlreadyApplied(context.Context, string) (bool, error) { return false, nil }

func (failingStore) Apply(context.Context, *benchv1.Envelope) error {
	return errors.New("effect failed")
}
