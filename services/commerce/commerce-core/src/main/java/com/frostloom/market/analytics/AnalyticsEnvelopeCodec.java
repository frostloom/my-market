package com.frostloom.market.analytics;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.util.Map;

/**
 * Encodes a fact into the shared async envelope v1.
 *
 * <p>The field set matches {@code docs/contracts/async-envelope.schema.json}:
 * the twelve required fields plus an optional {@code context}. Any field not
 * listed there is rejected by the Go decoder, so this codec emits only the
 * reviewed shape and never transport metadata (topic, partition key, broker
 * offsets) inside the envelope.
 */
public final class AnalyticsEnvelopeCodec {

    private static final ObjectMapper JSON = new ObjectMapper();

    private AnalyticsEnvelopeCodec() {
    }

    public static String encode(AnalyticsFact fact) {
        ObjectNode envelope = JSON.createObjectNode();
        envelope.put("event_id", fact.eventId());
        envelope.put("business_id", fact.businessId());
        envelope.put("idempotency_key", fact.idempotencyKey());
        envelope.put("domain_owner", fact.domainOwner());
        envelope.put("kind", "fact");
        envelope.put("type", fact.type());
        envelope.put("version", "v1");
        envelope.put("occurred_at", fact.occurredAt().toString());
        envelope.put("producer", fact.producer());
        envelope.put("aggregate_id", fact.aggregateId());
        envelope.put("aggregate_version", fact.aggregateVersion());
        if (fact.subjectId() != null && !fact.subjectId().isBlank()) {
            ObjectNode context = envelope.putObject("context");
            context.put("subject_id", fact.subjectId());
        }
        envelope.set("payload", JSON.valueToTree(fact.payload()));
        try {
            return JSON.writeValueAsString(envelope);
        } catch (JsonProcessingException invalid) {
            throw new IllegalArgumentException("analytics fact payload cannot be encoded", invalid);
        }
    }
}
