package com.frostloom.market.trade.messaging.rocketmq;

/**
 * Where a message that cannot be acted on is kept.
 *
 * <p>Only identity, a digest and a reason are stored. The raw body can carry a
 * buyer's data, and a failure log is not a place to keep it: an operator can
 * find the message by its id and re-read it from the broker, but the log itself
 * is not a second copy of everyone's orders.
 */
public interface InboxFailureStore {

    /** Records one unusable message; a redelivery of the same id is a no-op. */
    void record(String topic, String messageId, String eventId, String payloadSha,
            int payloadLen, String reason);
}
