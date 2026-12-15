package com.frostloom.market.analytics;

/**
 * Writes one fact into the durable analytics outbox.
 *
 * <p>The implementation uses the caller's connection and transaction: a fact
 * and the business row it describes commit together, and a rolled-back
 * business write leaves no fact behind.
 */
public interface AnalyticsFactOutbox {

    void record(AnalyticsFact fact);

    /** A no-op outbox for unit tests and deployments with analytics disabled. */
    static AnalyticsFactOutbox none() {
        return fact -> {
        };
    }
}
