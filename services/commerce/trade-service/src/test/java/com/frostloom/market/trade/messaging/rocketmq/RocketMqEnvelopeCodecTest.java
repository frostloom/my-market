package com.frostloom.market.trade.messaging.rocketmq;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import com.frostloom.market.trade.seckill.SeckillReservationCommand;
import org.junit.jupiter.api.Test;

/** Pins the JSON boundary shared with the Go RocketMQ producers. */
class RocketMqEnvelopeCodecTest {

    private static final ObjectMapper JSON = new ObjectMapper();
    private final RocketMqEnvelopeCodec codec = new RocketMqEnvelopeCodec();

    @Test
    void anOutboxEventBecomesAStrictTransportEnvelope() throws Exception {
        OutboxEvent event = new OutboxEvent("event-1", "FULFILLMENT_DUE", 42L,
                "{\"tradeId\":42}", "PENDING");

        JsonNode envelope = JSON.readTree(codec.encode(event, 1795771200000L));

        assertEquals("event-1", envelope.get("event_id").asText());
        assertEquals("FULFILLMENT_DUE", envelope.get("event_type").asText());
        assertEquals(1, envelope.get("schema_version").asInt());
        assertEquals("42", envelope.get("aggregate_id").asText());
        assertEquals(1, envelope.get("aggregate_version").asInt());
        assertEquals(1795771200000L, envelope.get("occurred_at_ms").asLong());
        assertEquals(42, envelope.get("payload").get("tradeId").asLong());
    }

    @Test
    void duplicateOrUnknownEnvelopeFieldsAreRefused() {
        String duplicate = """
                {"event_id":"e1","event_id":"e2","event_type":"x","schema_version":2,
                 "aggregate_id":"r","aggregate_version":1,"occurred_at_ms":1,"payload":{}}
                """;
        String unknown = """
                {"event_id":"e1","event_type":"x","schema_version":2,"aggregate_id":"r",
                 "aggregate_version":1,"occurred_at_ms":1,"payload":{},"secret":"leak"}
                """;

        assertThrows(IllegalArgumentException.class, () -> codec.decode(duplicate.getBytes()));
        assertThrows(IllegalArgumentException.class, () -> codec.decode(unknown.getBytes()));
    }

    @Test
    void aFrozenGoReservationMapsToTheTradeCommand() {
        String raw = """
                {"event_id":"seckill.reservation:S20261206100000000001",
                 "event_type":"seckill.reservation","schema_version":2,
                 "aggregate_id":"S20261206100000000001","aggregate_version":1,
                 "occurred_at_ms":1795771200000,
                 "payload":{"voucher":"S20261206100000000001","activity_id":9101,
                   "tenant_id":920701,"goods_id":6001,"price_cent":1990,
                   "face_cent":0,"bonus_cent":0,"item_type":1,"created_ms":1795771200000,
                   "event_id":"seckill.reservation:S20261206100000000001",
                   "transport_version":2,"policy_version":2,"ordinary_price_cent":2990,
                   "discount_deadline_ms":1795777200000,"allocation_id":77,
                   "promotion_version":3,"start_at_ms":1795770000000,"end_at_ms":1795777200000}}
                """;

        SeckillReservationCommand command = codec.decodeReservation(raw.getBytes());

        assertEquals("S20261206100000000001", command.reservationId());
        assertEquals(920701, command.tenantId());
        assertEquals(77, command.allocationId());
        assertEquals(9101, command.snapshot().activityId());
        assertEquals(6001, command.snapshot().skuId());
        assertEquals(1990, command.snapshot().seckillPriceCents());
        assertEquals(2990, command.snapshot().ordinaryPriceCents());
        assertEquals(1, command.snapshot().quantity());
        assertEquals(3, command.snapshot().promotionVersion());
    }

    @Test
    void legacyOrIdentityMismatchedReservationsAreRefused() {
        String legacy = validReservation().replace("\"policy_version\":2", "\"policy_version\":1");
        String mismatch = validReservation().replace("\"aggregate_id\":\"S20261206100000000001\"",
                "\"aggregate_id\":\"other\"");

        assertThrows(IllegalArgumentException.class, () -> codec.decodeReservation(legacy.getBytes()));
        assertThrows(IllegalArgumentException.class, () -> codec.decodeReservation(mismatch.getBytes()));
    }

    private static String validReservation() {
        return """
                {"event_id":"seckill.reservation:S20261206100000000001",
                 "event_type":"seckill.reservation","schema_version":2,
                 "aggregate_id":"S20261206100000000001","aggregate_version":1,
                 "occurred_at_ms":1795771200000,
                 "payload":{"voucher":"S20261206100000000001","activity_id":9101,
                   "tenant_id":920701,"goods_id":6001,"price_cent":1990,
                   "face_cent":0,"bonus_cent":0,"item_type":1,"created_ms":1795771200000,
                   "event_id":"seckill.reservation:S20261206100000000001",
                   "transport_version":2,"policy_version":2,"ordinary_price_cent":2990,
                   "discount_deadline_ms":1795777200000,"allocation_id":77,
                   "promotion_version":3,"start_at_ms":1795770000000,"end_at_ms":1795777200000}}
                """;
    }
}
