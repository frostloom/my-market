package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/frostloom/my-market/services/mall-seckill/internal/store"
	"time"
)

// HandleRocketMQ validates the raw envelope, never trusting a caller-supplied
// Event in place of Raw. Broker identity is the durable isolation key, including
// malformed envelopes whose payload/event_id cannot be decoded. The event type
// explicitly selects the reservation or promotion.prepare handler; there is no
// implicit fallback between the two.
func (h *Handler) HandleRocketMQ(ctx context.Context, d mallmq.Delivery) error {
	if d.Topic != seckill.RocketMQTopic || d.MessageID == "" {
		return errors.New("seckill: missing or foreign broker identity")
	}
	cause := d.ValidationError
	var envelope mallmq.Envelope
	if cause == nil {
		cause = json.Unmarshal(d.Raw, &envelope)
	}
	if cause == nil {
		cause = envelope.Validate()
	}
	if cause == nil {
		switch envelope.EventType {
		case seckill.PromotionPrepareEventType:
			err := h.HandlePromotionPrepare(ctx, envelope)
			if err == nil {
				return nil
			}
			if !store.IsPromotionMalformed(err) {
				return err
			}
			cause = err
		case seckill.PromotionDeadlineEventType:
			// A past-due natural deadline is forwarded on this NORMAL topic. The
			// store validates the exact four-field payload and the SQL task anchor;
			// a deterministic contradiction is durably isolated before ACK.
			err := h.st.HandlePromotionDeadline(ctx, envelope)
			if err == nil {
				return nil
			}
			if !store.IsPromotionDeadlineMalformed(err) {
				return err
			}
			cause = err
		case seckill.ReservationEventType:
			ev, err := store.DecodeOrderEvent(envelope.Payload)
			if err != nil {
				if errors.Is(err, seckill.ErrPolicyNotReady) {
					// A policy2 source missing its frozen window is retryable: leave the
					// delivery unacknowledged and do NOT durably isolate it as poison.
					return err
				}
				cause = err
			} else if ev.TransportVersion != seckill.TransportRocketMQ || envelope.EventID != ev.EventID || envelope.SchemaVersion != 2 || envelope.AggregateID != ev.Voucher || envelope.AggregateVersion != 1 || envelope.OccurredAtMs != ev.CreatedAtMs {
				cause = errors.New("seckill: envelope/reservation identity or version mismatch")
			} else {
				err = h.HandleEvent(ctx, envelope.Payload)
				if err == nil {
					return nil
				}
				var isolated *isolationError
				if !errors.As(err, &isolated) {
					return err
				}
				cause = err
			}
		default:
			cause = errors.New("seckill: unknown event type")
		}
	}
	if err := h.st.IsolateFailedMessage(ctx, seckill.RocketMQTopic, d.MessageID, d.Raw, cause); err != nil {
		return err
	}
	h.quarantined.Add(1)
	h.log.Error("seckill broker event durably isolated", "topic", d.Topic, "message_id", d.MessageID)
	return nil
}

// HandlePromotionPrepare dispatches one validated promotion.prepare envelope to
// the store's prepare core. A dependency error is returned unacknowledged; a
// deterministic malformed envelope is quarantined by the caller before ACK.
func (h *Handler) HandlePromotionPrepare(ctx context.Context, env mallmq.Envelope) error {
	return h.st.HandlePromotionPrepare(ctx, env)
}

// RunPromotionRelayLoop publishes the seckill-owned promotion.prepare intents.
// It is started only when RocketMQ is the selected transport; the ordinary order
// relay never claims these rows.
func (h *Handler) RunPromotionRelayLoop(ctx context.Context, publisher mallmq.Publisher, interval time.Duration) {
	h.runTaskLoop(ctx, interval, time.Second, "seckill promotion relay pass failed", func(ctx context.Context, now time.Time) error {
		return h.st.RelayPromotionIntents(ctx, publisher, now, 100)
	})
}

// RunPromotionDeadlineRelayLoop publishes the seckill-owned natural deadline
// intents. DELAY rows keep their original topic/due/raw; a past-due wake is
// forwarded on the NORMAL reservation topic. It starts only for RocketMQ.
func (h *Handler) RunPromotionDeadlineRelayLoop(ctx context.Context, delay, normal mallmq.Publisher, interval time.Duration) {
	h.runTaskLoop(ctx, interval, time.Second, "seckill promotion deadline relay pass failed", func(ctx context.Context, now time.Time) error {
		return h.st.RelayPromotionDeadlineIntents(ctx, delay, normal, now, 100)
	})
}

// RunPromotionDeadlineRecoveryLoop runs one bounded, fair pass over missing
// registrations and due receipts. Each item executes its own bounded three-phase
// Process, so a low bad ID cannot starve higher IDs and no single item can hold
// a shared batch lease.
func (h *Handler) RunPromotionDeadlineRecoveryLoop(ctx context.Context, interval time.Duration) {
	h.runTaskLoop(ctx, interval, 30*time.Second, "seckill promotion deadline recovery pass failed", func(ctx context.Context, now time.Time) error {
		return h.st.RunDuePromotionDeadlines(ctx, now, 100)
	})
}

// deliveryTimeoutFactory builds one bounded child context. Production passes
// context.WithTimeout; tests inject a factory that shortens the budget so a
// simulated processing exhaustion is observable without a real 15s wait.
type deliveryTimeoutFactory func(context.Context, time.Duration) (context.Context, context.CancelFunc)

// processAndAck is the single ACK-budget protocol shared by both receivers. It
// returns the handler and ACK errors separately so the caller can keep the
// existing counters (processingErrors only for a handler failure, commitErrors
// only for an ACK failure).
//
//   - promotion.deadline (deadline=true): process under a 15s child, cancel it,
//     then ACK under a FRESH 5s child derived from the original parent, so a slow
//     stop can never starve the ACK. A shorter/cancelled parent still wins.
//   - every other event: the original semantics — one shared 6s child covers both
//     processing and ACK, cancelled after the ACK.
//
// ACK is never attempted when the handler failed, so business/durable isolation
// always commits before an ACK.
func (h *Handler) processAndAck(ctx context.Context, deadline bool, handle, ack func(context.Context) error, timeout deliveryTimeoutFactory) (handleErr, ackErr error) {
	if deadline {
		processCtx, processCancel := timeout(ctx, 15*time.Second)
		handleErr = handle(processCtx)
		processCancel()
		if handleErr != nil {
			return handleErr, nil
		}
		ackCtx, ackCancel := timeout(ctx, 5*time.Second)
		ackErr = ack(ackCtx)
		ackCancel()
		return nil, ackErr
	}
	sharedCtx, sharedCancel := timeout(ctx, 6*time.Second)
	handleErr = handle(sharedCtx)
	if handleErr != nil {
		sharedCancel()
		return handleErr, nil
	}
	ackErr = ack(sharedCtx)
	sharedCancel()
	return nil, ackErr
}

// RunPromotionDeadlineReceiver consumes the independent DELAY group. It fetches
// one delivery at a time with a 30s invisibility, so the handler budget (three
// 5s phases + 5s ACK) always fits inside one lease; a 16-message batch would let
// later items' leases expire. Business done or durable isolation commits before
// ACK; a dependency error leaves that delivery unacknowledged.
func (h *Handler) RunPromotionDeadlineReceiver(ctx context.Context, receiver mallmq.Receiver) error {
	if store.NilClient(receiver) {
		return errors.New("seckill: promotion deadline receiver required")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ds, receiveErr := receiver.Receive(ctx, 1, 30*time.Second)
		for _, d := range ds {
			handleErr, ackErr := h.processAndAck(ctx, true,
				func(ctx context.Context) error { return h.HandlePromotionDeadlineDelivery(ctx, d) },
				func(ctx context.Context) error { return receiver.Ack(ctx, d) },
				context.WithTimeout)
			if ackErr != nil {
				h.commitErrors.Add(1)
			}
			if handleErr != nil {
				h.processingErrors.Add(1)
				h.log.Error("seckill promotion deadline remains unacknowledged", "message_id", d.MessageID, "error", handleErr)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if receiveErr != nil {
			h.log.Error("seckill promotion deadline receive failed", "error", receiveErr)
		}
		if receiveErr != nil || len(ds) == 0 {
			if err := waitRetry(ctx); err != nil {
				return err
			}
		}
	}
}

// HandlePromotionDeadlineDelivery validates the raw envelope, then runs the
// bounded store process. A deterministic rejection is durably isolated before
// the caller ACKs; a dependency/not-due/state error is returned unacknowledged.
func (h *Handler) HandlePromotionDeadlineDelivery(ctx context.Context, d mallmq.Delivery) error {
	if d.Topic != seckill.PromotionDeadlineTopic || d.MessageID == "" {
		return errors.New("seckill: missing or foreign deadline broker identity")
	}
	cause := d.ValidationError
	var envelope mallmq.Envelope
	if cause == nil {
		cause = json.Unmarshal(d.Raw, &envelope)
	}
	if cause == nil {
		cause = envelope.Validate()
	}
	if cause == nil {
		err := h.st.HandlePromotionDeadline(ctx, envelope)
		if err == nil {
			return nil
		}
		if !store.IsPromotionDeadlineMalformed(err) {
			return err
		}
		cause = err
	}
	if err := h.st.IsolateFailedMessage(ctx, seckill.PromotionDeadlineTopic, d.MessageID, d.Raw, cause); err != nil {
		return err
	}
	h.quarantined.Add(1)
	h.log.Error("seckill promotion deadline durably isolated", "message_id", d.MessageID)
	return nil
}

// Each delivery independently commits business or durable isolation before ACK.
// Dependency/ACK errors leave that delivery unacknowledged for idempotent broker
// redelivery; a bad item never prevents the rest of a fetched batch from running.
// The NORMAL receiver always fetches a 16-delivery batch (the deadline worker no
// longer forces batch=1, which starved reservation throughput). Only the
// promotion.deadline event type gets the larger 15s processing budget; every other
// reservation/prepare path keeps its 6s bound. Because processing is sequential,
// the NORMAL broker invisibility must cover the worst-case batch: 16 x (15s
// processing + 5s ACK) plus margin. A redelivered deadline event is an idempotent
// stale-generation skip, so 16-batching the NORMAL topic is safe.
func (h *Handler) RunRocketMQ(ctx context.Context, receiver mallmq.Receiver) error {
	if store.NilClient(receiver) {
		return errors.New("seckill: RocketMQ receiver required")
	}
	batch := int32(16)
	// Worst-case sequential batch lease: 16 x (15s deadline processing + 5s ACK),
	// plus margin. Well within the Receiver contract's 12h invisibility cap.
	invisible := time.Duration(batch)*(15*time.Second+5*time.Second) + 6*time.Minute
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ds, receiveErr := receiver.Receive(ctx, batch, invisible)
		for _, d := range ds {
			deadline := d.Event.EventType == seckill.PromotionDeadlineEventType
			handleErr, ackErr := h.processAndAck(ctx, deadline,
				func(ctx context.Context) error { return h.HandleRocketMQ(ctx, d) },
				func(ctx context.Context) error { return receiver.Ack(ctx, d) },
				context.WithTimeout)
			if ackErr != nil {
				h.commitErrors.Add(1)
			}
			if handleErr != nil {
				h.processingErrors.Add(1)
				h.log.Error("seckill RocketMQ delivery remains unacknowledged", "message_id", d.MessageID, "error", handleErr)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if receiveErr != nil {
			h.log.Error("seckill RocketMQ receive failed", "error", receiveErr)
		}
		if receiveErr != nil || len(ds) == 0 {
			if err := waitRetry(ctx); err != nil {
				return err
			}
		}
	}
}
