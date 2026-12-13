package com.frostloom.market.trade.messaging.rocketmq;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.core.StreamReadFeature;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;
import com.fasterxml.jackson.databind.json.JsonMapper;
import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import com.frostloom.market.trade.seckill.SeckillCampaignEndCommand;
import com.frostloom.market.trade.seckill.SeckillPromotionPrepareCommand;
import com.frostloom.market.trade.seckill.SeckillReleaseCommand;
import com.frostloom.market.trade.seckill.SeckillReservationCommand;
import com.frostloom.market.trade.seckill.SeckillReservationSnapshot;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.util.HashSet;
import java.util.Iterator;
import java.util.Set;

/** Strict JSON codec for the RocketMQ boundary shared with Go. */
public final class RocketMqEnvelopeCodec {

    private static final Set<String> ENVELOPE_FIELDS = Set.of(
            "event_id", "event_type", "schema_version", "aggregate_id",
            "aggregate_version", "occurred_at_ms", "payload");
    private static final Set<String> RESERVATION_FIELDS = Set.of(
            "voucher", "activity_id", "tenant_id", "goods_id", "price_cent",
            "face_cent", "bonus_cent", "item_type", "created_ms", "event_id",
            "transport_version", "policy_version", "ordinary_price_cent",
            "discount_deadline_ms", "allocation_id", "promotion_version",
            "start_at_ms", "end_at_ms");
    private static final Set<String> RELEASE_FIELDS = Set.of("reservation_id", "reason");
    private static final Set<String> CAMPAIGN_END_FIELDS = Set.of(
            "activity_id", "allocation_id", "promotion_version");
    private static final Set<String> PREPARE_FIELDS = Set.of(
            "schema_version", "activity_id", "goods_id", "allocation_id",
            "allocation_source", "quantity", "ordinary_price_cent", "seckill_price_cent",
            "start_at_ms", "end_at_ms", "effective_deadline_ms", "promotion_version",
            "item_type", "face_cent", "bonus_cent", "operator");

    private final ObjectMapper json = JsonMapper.builder()
            .enable(StreamReadFeature.STRICT_DUPLICATE_DETECTION)
            .build();

    /** Encodes one durable outbox row without changing its stable identity. */
    public byte[] encode(OutboxEvent event, long occurredAtMillis) {
        if (event == null || event.eventId() == null || event.eventId().isBlank()
                || event.eventType() == null || event.eventType().isBlank()
                || event.aggregateId() <= 0 || occurredAtMillis <= 0) {
            throw new IllegalArgumentException("an outbox envelope needs stable identity and time");
        }
        try {
            JsonNode payload = json.readTree(event.payload());
            if (payload == null || !payload.isObject()) {
                throw new IllegalArgumentException("an outbox payload must be a JSON object");
            }
            ObjectNode envelope = json.createObjectNode();
            envelope.put("event_id", event.eventId());
            envelope.put("event_type", event.eventType());
            envelope.put("schema_version", 1);
            envelope.put("aggregate_id", Long.toString(event.aggregateId()));
            envelope.put("aggregate_version", 1);
            envelope.put("occurred_at_ms", occurredAtMillis);
            envelope.set("payload", payload);
            return json.writeValueAsBytes(envelope);
        } catch (JsonProcessingException invalidPayload) {
            throw new IllegalArgumentException("outbox payload is not valid JSON", invalidPayload);
        }
    }

    /** Parses and validates a transport envelope, rejecting any ambiguous shape. */
    public RocketMqEnvelope decode(byte[] raw) {
        try {
            JsonNode root = json.readTree(raw);
            requireObject(root, "RocketMQ envelope");
            requireExactFields(root, ENVELOPE_FIELDS, "RocketMQ envelope");
            String eventId = requiredText(root, "event_id");
            String eventType = requiredText(root, "event_type");
            int schemaVersion = requiredPositiveInt(root, "schema_version");
            String aggregateId = requiredText(root, "aggregate_id");
            long aggregateVersion = requiredPositiveLong(root, "aggregate_version");
            long occurredAtMillis = requiredPositiveLong(root, "occurred_at_ms");
            JsonNode payload = root.get("payload");
            requireObject(payload, "RocketMQ payload");
            return new RocketMqEnvelope(eventId, eventType, schemaVersion, aggregateId,
                    aggregateVersion, occurredAtMillis, payload.deepCopy());
        } catch (IOException malformed) {
            throw new IllegalArgumentException("RocketMQ envelope is not strict JSON", malformed);
        }
    }

    /** Converts Go's frozen policy-2 reservation envelope into Trade's command. */
    public SeckillReservationCommand decodeReservation(byte[] raw) {
        RocketMqEnvelope envelope = decode(raw);
        if (!"seckill.reservation".equals(envelope.eventType()) || envelope.schemaVersion() != 2
                || envelope.aggregateVersion() != 1) {
            throw new IllegalArgumentException("not a policy-2 seckill reservation envelope");
        }
        JsonNode payload = envelope.payload();
        requireExactFields(payload, RESERVATION_FIELDS, "seckill reservation payload");
        String voucher = requiredText(payload, "voucher");
        String payloadEventId = requiredText(payload, "event_id");
        long activityId = requiredPositiveLong(payload, "activity_id");
        long tenantId = requiredPositiveLong(payload, "tenant_id");
        long goodsId = requiredPositiveLong(payload, "goods_id");
        long seckillPrice = requiredPositiveLong(payload, "price_cent");
        long ordinaryPrice = requiredPositiveLong(payload, "ordinary_price_cent");
        long createdAt = requiredPositiveLong(payload, "created_ms");
        long allocationId = requiredPositiveLong(payload, "allocation_id");
        long promotionVersion = requiredPositiveLong(payload, "promotion_version");
        long startAt = requiredPositiveLong(payload, "start_at_ms");
        long endAt = requiredPositiveLong(payload, "end_at_ms");
        long deadline = requiredPositiveLong(payload, "discount_deadline_ms");
        int transportVersion = requiredPositiveInt(payload, "transport_version");
        int policyVersion = requiredPositiveInt(payload, "policy_version");
        requiredNonNegativeLong(payload, "face_cent");
        requiredNonNegativeLong(payload, "bonus_cent");
        requiredNonNegativeLong(payload, "item_type");

        String expectedEventId = "seckill.reservation:" + voucher;
        if (!expectedEventId.equals(envelope.eventId()) || !expectedEventId.equals(payloadEventId)
                || !voucher.equals(envelope.aggregateId())
                || envelope.occurredAtMillis() != createdAt
                || transportVersion != 2 || policyVersion != 2
                || endAt <= startAt || deadline != endAt
                || createdAt < startAt || createdAt >= endAt
                || seckillPrice > ordinaryPrice) {
            throw new IllegalArgumentException("seckill reservation identity or frozen snapshot mismatch");
        }
        return new SeckillReservationCommand(voucher, tenantId, allocationId,
                new SeckillReservationSnapshot(activityId, goodsId, seckillPrice, ordinaryPrice,
                        1, startAt, endAt, createdAt, promotionVersion));
    }

    /** Converts Go's reservation release command into Trade's stock decision. */
    public SeckillReleaseCommand decodeRelease(byte[] raw) {
        RocketMqEnvelope envelope = decode(raw);
        if (!"seckill.reservation.release_requested".equals(envelope.eventType())
                || envelope.schemaVersion() != 2 || envelope.aggregateVersion() != 1) {
            throw new IllegalArgumentException("not a policy-2 seckill release envelope");
        }
        JsonNode payload = envelope.payload();
        requireExactFields(payload, RELEASE_FIELDS, "seckill release payload");
        String reservationId = requiredText(payload, "reservation_id");
        String reason = requiredText(payload, "reason");
        String expectedEventId = "seckill.reservation.release_requested:" + reservationId;
        if (!expectedEventId.equals(envelope.eventId())
                || !reservationId.equals(envelope.aggregateId())) {
            throw new IllegalArgumentException("seckill release identity mismatch");
        }
        return new SeckillReleaseCommand(reservationId, reason);
    }

    /** Converts Go's campaign-end command into Trade's allocation close. */
    public SeckillCampaignEndCommand decodeCampaignEnd(byte[] raw) {
        RocketMqEnvelope envelope = decode(raw);
        if (!"seckill.campaign.end_requested".equals(envelope.eventType())
                || envelope.schemaVersion() != 2 || envelope.aggregateVersion() <= 0) {
            throw new IllegalArgumentException("not a policy-2 campaign-end envelope");
        }
        JsonNode payload = envelope.payload();
        requireExactFields(payload, CAMPAIGN_END_FIELDS, "campaign-end payload");
        long activityId = requiredPositiveLong(payload, "activity_id");
        long allocationId = requiredPositiveLong(payload, "allocation_id");
        long promotionVersion = requiredPositiveLong(payload, "promotion_version");
        String expectedEventId = "seckill.campaign.end_requested:" + activityId + ":"
                + promotionVersion;
        if (!expectedEventId.equals(envelope.eventId())
                || !Long.toString(activityId).equals(envelope.aggregateId())
                || envelope.aggregateVersion() != promotionVersion) {
            throw new IllegalArgumentException("campaign-end identity mismatch");
        }
        return new SeckillCampaignEndCommand(activityId, allocationId, promotionVersion);
    }

    /** Converts Go's frozen campaign prepare into one Trade allocation. */
    public SeckillPromotionPrepareCommand decodePromotionPrepare(byte[] raw) {
        RocketMqEnvelope envelope = decode(raw);
        if (!"promotion.prepare".equals(envelope.eventType())
                || envelope.schemaVersion() != 1 || envelope.aggregateVersion() <= 0) {
            throw new IllegalArgumentException("not a promotion-prepare envelope");
        }
        JsonNode payload = envelope.payload();
        requireExactFields(payload, PREPARE_FIELDS, "promotion-prepare payload");
        long schemaVersion = requiredPositiveLong(payload, "schema_version");
        long activityId = requiredPositiveLong(payload, "activity_id");
        long skuId = requiredPositiveLong(payload, "goods_id");
        long externalAllocationId = requiredPositiveLong(payload, "allocation_id");
        String source = requiredText(payload, "allocation_source");
        long quantity = requiredPositiveLong(payload, "quantity");
        long ordinaryPrice = requiredNonNegativeLong(payload, "ordinary_price_cent");
        long seckillPrice = requiredNonNegativeLong(payload, "seckill_price_cent");
        long startAt = requiredPositiveLong(payload, "start_at_ms");
        long endAt = requiredPositiveLong(payload, "end_at_ms");
        long deadline = requiredPositiveLong(payload, "effective_deadline_ms");
        long promotionVersion = requiredPositiveLong(payload, "promotion_version");
        long itemType = requiredPositiveLong(payload, "item_type");
        requiredNonNegativeLong(payload, "face_cent");
        requiredNonNegativeLong(payload, "bonus_cent");
        requiredText(payload, "operator");
        String expectedEventId = "promotion.prepare:" + activityId + ":" + promotionVersion;
        if (schemaVersion != 1 || quantity > Integer.MAX_VALUE
                || !(("finite_goods".equals(source) || "unlimited".equals(source)))
                || (itemType != 1 && itemType != 2) || endAt <= startAt
                || deadline <= startAt || deadline > endAt
                || seckillPrice > ordinaryPrice
                || !expectedEventId.equals(envelope.eventId())
                || !Long.toString(activityId).equals(envelope.aggregateId())
                || envelope.aggregateVersion() != promotionVersion) {
            throw new IllegalArgumentException("promotion-prepare identity or frozen facts mismatch");
        }
        return new SeckillPromotionPrepareCommand(activityId, externalAllocationId, skuId,
                quantity, promotionVersion);
    }

    private static void requireObject(JsonNode node, String label) {
        if (node == null || !node.isObject()) {
            throw new IllegalArgumentException(label + " must be a JSON object");
        }
    }

    private static void requireExactFields(JsonNode node, Set<String> expected, String label) {
        requireObject(node, label);
        Set<String> actual = new HashSet<>();
        Iterator<String> names = node.fieldNames();
        names.forEachRemaining(actual::add);
        if (!actual.equals(expected)) {
            throw new IllegalArgumentException(label + " field set is " + actual + ", want " + expected);
        }
        for (String field : expected) {
            if (node.get(field) == null || node.get(field).isNull()) {
                throw new IllegalArgumentException(label + " has null " + field);
            }
        }
    }

    private static String requiredText(JsonNode node, String field) {
        JsonNode value = node.get(field);
        if (value == null || !value.isTextual() || value.textValue().isBlank()) {
            throw new IllegalArgumentException(field + " must be non-blank text");
        }
        return value.textValue();
    }

    private static int requiredPositiveInt(JsonNode node, String field) {
        long value = requiredPositiveLong(node, field);
        if (value > Integer.MAX_VALUE) {
            throw new IllegalArgumentException(field + " exceeds int range");
        }
        return (int) value;
    }

    private static long requiredPositiveLong(JsonNode node, String field) {
        long value = requiredNonNegativeLong(node, field);
        if (value == 0) {
            throw new IllegalArgumentException(field + " must be positive");
        }
        return value;
    }

    private static long requiredNonNegativeLong(JsonNode node, String field) {
        JsonNode value = node.get(field);
        if (value == null || !value.isIntegralNumber() || !value.canConvertToLong()
                || value.longValue() < 0) {
            throw new IllegalArgumentException(field + " must be a non-negative integer");
        }
        return value.longValue();
    }

    /** Validated transport envelope. */
    public record RocketMqEnvelope(String eventId, String eventType, int schemaVersion,
            String aggregateId, long aggregateVersion, long occurredAtMillis, JsonNode payload) {
    }
}
