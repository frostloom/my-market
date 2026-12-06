package com.frostloom.market.trade.messaging.outbox;

/**
 * Remembers which events a consumer has already applied.
 *
 * <p>At-least-once delivery is the contract: RocketMQ may hand the same message
 * to a consumer twice, and a retried send may carry a message the consumer has
 * already processed. The stable event id is what makes the second delivery
 * recognisable; without this, a duplicate fulfilment event ships twice.
 */
public interface InboxDeduplicator {

    /**
     * Records the event as applied, returning {@code false} when it had already
     * been applied by this consumer.
     */
    boolean claim(String consumer, String eventId);
}
