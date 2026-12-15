package com.frostloom.market.trade.analytics;

/**
 * Delivers one outbox row to a broker.
 *
 * <p>Only a broker acknowledgement is success. A timeout or lost response is
 * unknown: the row stays PENDING and the next sweep re-sends the same
 * {@code event_id}, which the sink deduplicates on its primary key.
 */
public interface AnalyticsFactSender {

    void send(AnalyticsOutboxRow row) throws AnalyticsSendException;

    final class AnalyticsSendException extends Exception {

        private static final long serialVersionUID = 1L;

        public AnalyticsSendException(String message, Throwable cause) {
            super(message, cause);
        }
    }
}
