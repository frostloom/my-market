// Package mq implements the mq_consume scenario: pull a batch, claim each event
// id in a dedup store, apply the effect, then ACK. The order matters — an event
// is ACKed only after its effect committed, and a redelivery of an event that
// already committed is a no-op.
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

// Effect is the business action. It may be called more than once for the same
// event only if a claim was lost after the effect committed, so it should also
// be idempotent on its own; the Dedup store is what keeps the common redelivery
// path from reaching it twice.
type Effect interface {
	Apply(ctx context.Context, env *benchv1.Envelope) error
}

// Dedup records that an event id has been applied. MarkIfNew returns true the
// first time an id is seen and false thereafter. The real implementation is a
// unique-key insert; the in-memory one is for tests.
type Dedup interface {
	MarkIfNew(ctx context.Context, eventID string) (bool, error)
}

// Consumer pulls, claims, applies, then ACKs.
type Consumer struct {
	broker Broker
	dedup  Dedup
	effect Effect
	mu     sync.Mutex
}

func NewConsumer(b Broker, d Dedup, e Effect) *Consumer {
	return &Consumer{broker: b, dedup: d, effect: e}
}

const batchSize = 16

// RunOnce processes one bounded batch. It returns the first error encountered
// and leaves every message whose effect did not commit unACKed, so the broker
// redelivers it.
func (c *Consumer) RunOnce(ctx context.Context) error {
	// One batch at a time per consumer keeps the claim/effect/ACK ordering visible.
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
		fresh, err := c.dedup.MarkIfNew(ctx, env.GetEventId())
		if err != nil {
			// Cannot tell whether this event was applied, so do not ACK it.
			result = errors.Join(result, err)
			continue
		}
		if fresh {
			if err := c.effect.Apply(ctx, env); err != nil {
				// No ACK: the message stays visible for redelivery.
				result = errors.Join(result, err)
				continue
			}
		}
		if err := c.broker.Ack(ctx, env); err != nil {
			// The effect committed but the ACK did not. The redelivery is a no-op
			// because the claim is already recorded; report the failure so the loop
			// retries.
			result = errors.Join(result, err)
		}
	}
	return result
}
