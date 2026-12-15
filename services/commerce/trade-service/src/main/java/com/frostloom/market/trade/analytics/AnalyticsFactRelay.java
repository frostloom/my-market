package com.frostloom.market.trade.analytics;

import java.util.List;

/**
 * Relays PENDING analytics facts to Kafka.
 *
 * <p>A send that is acknowledged marks the row SENT; a failed or unknown send
 * leaves it PENDING so the same immutable envelope is retried. One stuck row
 * does not block the rows behind it.
 */
public final class AnalyticsFactRelay {

    private final JdbcAnalyticsRelayStore store;
    private final AnalyticsFactSender sender;

    public AnalyticsFactRelay(JdbcAnalyticsRelayStore store, AnalyticsFactSender sender) {
        this.store = store;
        this.sender = sender;
    }

    public int sweep(int limit) {
        List<AnalyticsOutboxRow> pending = store.pending(limit);
        int acknowledged = 0;
        for (AnalyticsOutboxRow row : pending) {
            try {
                sender.send(row);
                store.markSent(row.eventId());
                acknowledged++;
            } catch (AnalyticsFactSender.AnalyticsSendException unknown) {
                store.recordAttempt(row.eventId());
            }
        }
        return acknowledged;
    }
}
