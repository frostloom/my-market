package com.frostloom.market.analytics;

import java.time.Instant;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.Map;

/**
 * One committed commerce fact in the shared async envelope v1.
 *
 * <p>The record is transport-neutral except for the last two fields: the
 * Kafka topic and partition key come from the frozen binding in
 * {@code contracts/bindings/kafka.yaml}, not from the domain payload. The
 * envelope's {@code event_id} is stable for the same logical fact so a
 * redelivery reuses it and a duplicate outbox insert is a no-op.
 */
public record AnalyticsFact(
        String eventId,
        String businessId,
        String idempotencyKey,
        String domainOwner,
        String type,
        Instant occurredAt,
        String producer,
        String aggregateId,
        String aggregateVersion,
        String subjectId,
        Map<String, Object> payload,
        String topic,
        String partitionKey) {

    public AnalyticsFact {
        requireText(eventId, "eventId");
        requireText(businessId, "businessId");
        requireText(idempotencyKey, "idempotencyKey");
        requireText(domainOwner, "domainOwner");
        requireText(type, "type");
        requireText(producer, "producer");
        requireText(aggregateId, "aggregateId");
        requireText(aggregateVersion, "aggregateVersion");
        requireText(topic, "topic");
        requireText(partitionKey, "partitionKey");
        if (occurredAt == null) {
            throw new IllegalArgumentException("occurredAt must not be null");
        }
        if (payload == null || payload.isEmpty()) {
            throw new IllegalArgumentException("payload must not be empty");
        }
        payload = Collections.unmodifiableMap(new LinkedHashMap<>(payload));
    }

    private static void requireText(String value, String label) {
        if (value == null || value.isBlank()) {
            throw new IllegalArgumentException(label + " must not be blank");
        }
    }
}
