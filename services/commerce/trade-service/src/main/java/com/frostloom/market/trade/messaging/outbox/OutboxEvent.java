package com.frostloom.market.trade.messaging.outbox;

/**
 * A durable event, enqueued in the same transaction as the state it describes.
 *
 * <p>The event id is a function of the event type and the aggregate id, not a
 * random value: a re-send after an ambiguous broker response must carry the
 * same id, or the consumer cannot deduplicate and fulfils twice. RocketMQ
 * accepting a message is not business completion; this row is what makes the
 * send retryable until it is acknowledged.
 */
public record OutboxEvent(
        String eventId,
        String eventType,
        long aggregateId,
        String payload,
        String status) {

    public OutboxEvent withStatus(String newStatus) {
        return new OutboxEvent(eventId, eventType, aggregateId, payload, newStatus);
    }
}
