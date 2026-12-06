package com.frostloom.market.trade.messaging.outbox;

/**
 * Sends one event to RocketMQ.
 *
 * <p>The only two outcomes the relay may trust are an explicit acknowledgement
 * and an explicit refusal. Anything else — a timeout, a dropped connection, a
 * process death mid-send — is unknown, and an unknown send must be retried with
 * the same event id rather than treated as delivered or as failed.
 */
public interface EventSender {

    /** Sends the event; returns only when the broker has acknowledged it. */
    void send(OutboxEvent event) throws SendUnknownException;

    /** The broker's response was lost or ambiguous; the send may or may not have happened. */
    class SendUnknownException extends Exception {

        private static final long serialVersionUID = 1L;

        public SendUnknownException(String message, Throwable cause) {
            super(message, cause);
        }
    }
}
