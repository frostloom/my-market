package com.frostloom.market.trade.analytics;

/** One PENDING analytics_outbox row as the Kafka relay reads it. */
public record AnalyticsOutboxRow(
        String eventId, String topic, String partitionKey, String envelopeJson) {
}
