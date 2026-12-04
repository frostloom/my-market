// Package mq implements the mq_consume scenario: read whether an event already
// committed, apply the effect, then ACK. The order matters — an event is ACKed
// only after its effect committed, and a redelivery of an event that already
// committed is a no-op.
//
// The dedup is deliberately NOT a separate claim step. A claim that is written
// before the effect and survives a failed effect makes the redelivery skip the
// effect, silently losing the event. Instead the store reports what committed,
// and the effect writes its own record in the same transaction as the business
// change — so "applied" and "recorded" cannot disagree.
package mq

import (
	"context"
	"errors"
	"sync"

	benchv1 "github.com/frostloom/my-market/benchmarks/polyglot/gen"
)

// Broker is the minimal surface the consumer needs. The real adapter wraps the
// RocketMQ proxy; the tests drive a fake so delivery and ACK outcomes are exact.
type Broker interface {
	Receive(ctx context.Context, max int) ([]*benchv1.Envelope, error)
	Ack(ctx context.Context, env *benchv1.Envelope) error
}

// Store answers whether an event's effect already committed, and applies the
// effect. One implementation backs both — the real one with a unique key on
// event_id written in the effect's own transaction — so AlreadyApplied can
// never say "yes" for an effect that did not commit.
type Store interface {
	AlreadyApplied(ctx context.Context, eventID string) (bool, error)
	Apply(ctx context.Context, env *benchv1.Envelope) error
}

// Consumer reads, checks, applies, then ACKs.
type Consumer struct {
	broker Broker
	store  Store
	mu     sync.Mutex
}

func NewConsumer(b Broker, s Store) *Consumer {
	return &Consumer{broker: b, store: s}
}

const batchSize = 16

// RunOnce processes one bounded batch. It returns the first error encountered
// and leaves every message whose effect did not commit unACKed, so the broker
// redelivers it.
func (c *Consumer) RunOnce(ctx context.Context) error {
	// One batch at a time per consumer keeps the check/effect/ACK ordering visible.
	c.mu.Lock()
	defer c.mu.Unlock()

	batch, err := c.broker.Receive(ctx, batchSize)
	if err != nil {
		return err
	}
	var result error
	for _, env := range batch {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		applied, err := c.store.AlreadyApplied(ctx, env.GetEventId())
		if err != nil {
			// Cannot tell whether this event was applied, so do not ACK it.
			result = errors.Join(result, err)
			continue
		}
		if !applied {
			if err := c.store.Apply(ctx, env); err != nil {
				// No ACK: the message stays visible for redelivery, and because
				// nothing recorded the event, the retry applies it.
				result = errors.Join(result, err)
				continue
			}
		}
		if err := c.broker.Ack(ctx, env); err != nil {
			// The effect committed but the ACK did not. The redelivery is a no-op
			// because AlreadyApplied now reports true; report the failure so the
			// loop retries.
			result = errors.Join(result, err)
		}
	}
	return result
}
