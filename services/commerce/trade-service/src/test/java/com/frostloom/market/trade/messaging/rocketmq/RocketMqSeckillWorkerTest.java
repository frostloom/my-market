package com.frostloom.market.trade.messaging.rocketmq;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.seckill.SeckillOrderConsumer;
import com.frostloom.market.trade.seckill.SeckillOrderRepository;
import com.frostloom.market.trade.seckill.SeckillAllocationCatalog;
import com.frostloom.market.trade.seckill.SeckillPromotionPrepareCommand;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import org.junit.jupiter.api.Test;

/**
 * The seckill consumer's decisions: applied, poison, or retry.
 *
 * <p>The distinction is the whole safety property. A poison message that is
 * retried stalls the topic; an infrastructure failure that is recorded as
 * poison drops a buyer's order. The worker separates them by whose fault the
 * failure is, and these tests pin that split.
 *
 * <p>Each test names the production change that would make it fail.
 */
class RocketMqSeckillWorkerTest {

    private final StubAllocations allocations = new StubAllocations();
    private final RecordingFailures failures = new RecordingFailures();
    private final SeckillOrderConsumer consumer = new SeckillOrderConsumer(allocations);
    private final RocketMqSeckillWorker worker = new RocketMqSeckillWorker(
            new RocketMqEnvelopeCodec(), consumer, failures, "mall_seckill_orders_v2");

    /** Fails if a valid reservation does not create its order. */
    @Test
    void aValidReservationCreatesItsOrderAndIsAcknowledged() {
        allocations.issue(9L, 9113L, 1L);

        RocketMqSeckillWorker.Outcome outcome = worker.handle("msg-1", reservation("V1", 9L));

        assertEquals(RocketMqSeckillWorker.Outcome.APPLIED, outcome);
        assertTrue(outcome.acknowledge(), "an applied message is acknowledged");
        assertEquals(1, allocations.reservations.size(), "the reservation is taken");
        assertTrue(failures.records.isEmpty(), "nothing is recorded as poison");
    }

    /**
     * Fails if a redelivery creates a second order or takes a second unit. The
     * transport is at-least-once; the reservation id is the idempotency key.
     */
    @Test
    void aRedeliveredReservationIsTheSameOrder() {
        allocations.issue(9L, 9113L, 1L);
        worker.handle("msg-1", reservation("V1", 9L));

        RocketMqSeckillWorker.Outcome second = worker.handle("msg-1", reservation("V1", 9L));

        assertEquals(RocketMqSeckillWorker.Outcome.APPLIED, second);
        assertEquals(1, allocations.reservations.size(), "one reservation, not two");
        assertEquals(1L, allocations.held.get(9L), "one unit held, not two");
    }

    /** Fails if Go's allocation id is used without the prepare mapping. */
    @Test
    void aPromotionPrepareProvisionsTheTradeAllocation() {
        allocations.issue(99L, 9113L, 1L);
        RecordingAllocationCatalog catalog = new RecordingAllocationCatalog();
        RocketMqSeckillWorker mapped = new RocketMqSeckillWorker(
                new RocketMqEnvelopeCodec(),
                new SeckillOrderConsumer(allocations, catalog), failures,
                "mall_seckill_orders_v2");

        RocketMqSeckillWorker.Outcome prepared =
                mapped.handle("msg-prepare", promotionPrepareRequested(9L, 1L, 1L));
        RocketMqSeckillWorker.Outcome reserved =
                mapped.handle("msg-reserve", reservation("V1", 9L));

        assertEquals(RocketMqSeckillWorker.Outcome.APPLIED, prepared);
        assertEquals(RocketMqSeckillWorker.Outcome.APPLIED, reserved);
        assertEquals(1, catalog.prepares);
        assertEquals(1L, allocations.held.get(99L), "Trade's internal allocation holds the unit");
        assertEquals(0L, allocations.held.getOrDefault(9L, 0L));
        catalog.mappingReady = false;
        assertEquals(RocketMqSeckillWorker.Outcome.APPLIED, mapped.handle("msg-replay",
                reservation("V1", 9L)), "an existing order replays without the mapping");
    }

    /** Fails if a reservation that arrives before prepare is dropped as poison. */
    @Test
    void aReservationWithoutItsPrepareMappingIsRetried() {
        allocations.issue(9L, 9113L, 1L);
        RecordingAllocationCatalog catalog = new RecordingAllocationCatalog();
        catalog.mappingReady = false;
        RocketMqSeckillWorker mapped = new RocketMqSeckillWorker(
                new RocketMqEnvelopeCodec(),
                new SeckillOrderConsumer(allocations, catalog), failures,
                "mall_seckill_orders_v2");

        RocketMqSeckillWorker.Outcome outcome =
                mapped.handle("msg-before-prepare", reservation("V1", 9L));

        assertEquals(RocketMqSeckillWorker.Outcome.RETRY, outcome);
        assertEquals(0, allocations.reservations.size());
        assertTrue(failures.records.isEmpty(), "an ordering delay is not poison");
    }

    /**
     * Fails if a malformed body is retried forever. A body that is not a valid
     * envelope can never become one, so it must be recorded and acknowledged.
     */
    @Test
    void aMalformedBodyIsRecordedAsPoisonAndAcknowledged() {
        RocketMqSeckillWorker.Outcome outcome =
                worker.handle("msg-2", "{\"not\":\"an envelope\"}".getBytes());

        assertEquals(RocketMqSeckillWorker.Outcome.POISON, outcome);
        assertTrue(outcome.acknowledge(), "poison is acknowledged so it cannot stall the topic");
        assertEquals(1, failures.records.size());
        assertEquals("msg-2", failures.records.get(0).messageId());
        assertEquals(0, allocations.reservations.size(), "no stock moves for a bad message");
    }

    /** Fails if a valid release command does not return its reservation unit. */
    @Test
    void aReleaseCommandReturnsItsReservationExactlyOnce() {
        allocations.issue(9L, 9113L, 1L);
        worker.handle("msg-1", reservation("V1", 9L));

        RocketMqSeckillWorker.Outcome outcome =
                worker.handle("msg-3", releaseRequested("V1", "ACTIVE_CAMPAIGN"));
        RocketMqSeckillWorker.Outcome replay =
                worker.handle("msg-4", releaseRequested("V1", "ACTIVE_CAMPAIGN"));

        assertEquals(RocketMqSeckillWorker.Outcome.APPLIED, outcome);
        assertEquals(RocketMqSeckillWorker.Outcome.APPLIED, replay);
        assertEquals(2, allocations.releases, "both deliveries reached the idempotent release");
        assertEquals(1, allocations.released.size(), "the unit was released once");
        assertTrue(failures.records.isEmpty());
    }

    @Test
    void anUnknownReleaseReasonIsPoison() {
        RocketMqSeckillWorker.Outcome outcome =
                worker.handle("msg-3", releaseRequested("V1", "GUESS"));

        assertEquals(RocketMqSeckillWorker.Outcome.POISON, outcome);
        assertEquals(0, allocations.releases);
        assertEquals(1, failures.records.size());
    }

    /** Fails if a stopped Go campaign leaves its Trade allocation open. */
    @Test
    void aCampaignEndReturnsTheAllocationRemainder() {
        allocations.issue(9L, 9113L, 1L);

        RocketMqSeckillWorker.Outcome outcome =
                worker.handle("msg-end", campaignEndRequested(9L, 1L, 2L));

        assertEquals(RocketMqSeckillWorker.Outcome.APPLIED, outcome);
        assertEquals(1, allocations.closes);
        assertTrue(failures.records.isEmpty());
    }

    /** Fails if a campaign end for another activity is retried forever. */
    @Test
    void aCampaignEndForAnotherActivityIsPoison() {
        allocations.issue(9L, 9113L, 1L);

        RocketMqSeckillWorker.Outcome outcome =
                worker.handle("msg-end-wrong", campaignEndRequested(9L, 2L, 2L));

        assertEquals(RocketMqSeckillWorker.Outcome.POISON, outcome);
        assertEquals(0, allocations.closes);
        assertEquals(1, failures.records.size());
    }

    /**
     * Fails if an infrastructure failure is recorded as poison. A database
     * outage is the world's fault, not the message's; acknowledging it would
     * drop the buyer's order for good.
     */
    @Test
    void aDependencyFailureIsRetriedNotRecorded() {
        allocations.issue(9L, 9113L, 1L);
        allocations.failWith = new IllegalStateException("database is down");

        RocketMqSeckillWorker.Outcome outcome = worker.handle("msg-4", reservation("V1", 9L));

        assertEquals(RocketMqSeckillWorker.Outcome.RETRY, outcome);
        assertFalse(outcome.acknowledge(), "a dependency failure is not acknowledged");
        assertTrue(failures.records.isEmpty(), "the world's fault is not the message's");
    }

    /**
     * Fails if a message whose frozen facts conflict with Trade's allocation is
     * retried. That conflict is deterministic: the allocation will never
     * belong to that activity, so redelivery cannot help.
     */
    @Test
    void aReservationForTheWrongAllocationIsPoison() {
        allocations.issue(9L, 9113L, 1L);

        RocketMqSeckillWorker.Outcome outcome =
                worker.handle("msg-5", reservationForActivity("V1", 9L, 77L));

        assertEquals(RocketMqSeckillWorker.Outcome.POISON, outcome);
        assertTrue(outcome.acknowledge());
        assertEquals(1, failures.records.size());
        assertEquals(0, allocations.reservations.size(), "no stock moves on a conflict");
    }

    /**
     * Fails if a retry outcome is acknowledged. Acknowledging it retires the
     * message for good, so the buyer's order is never created — the exact loss
     * the retry outcome exists to prevent.
     */
    @Test
    void drainAcknowledgesAppliedAndPoisonButNotRetry() throws Exception {
        allocations.issue(9L, 9113L, 1L);
        allocations.failForReservation = "V2";
        allocations.failWith = new IllegalStateException("database is down");
        FakeSource source = new FakeSource(
                new SeckillMessageSource.Delivery("msg-ok", reservation("V1", 9L)),
                new SeckillMessageSource.Delivery("msg-bad", "garbage".getBytes()),
                new SeckillMessageSource.Delivery("msg-retry", reservation("V2", 9L)));

        worker.drain(source, 10);

        assertEquals(2, source.acknowledged.size(),
                "the applied and the poison are both retired");
        assertTrue(source.acknowledged.contains("msg-ok"));
        assertTrue(source.acknowledged.contains("msg-bad"));
        assertFalse(source.acknowledged.contains("msg-retry"),
                "the retry stays for redelivery");
        assertTrue(source.released.contains("msg-retry"),
                "and it is handed back so the broker redelivers it");
    }

    @Test
    void drainLeavesARetryUnacknowledged() throws Exception {
        allocations.issue(9L, 9113L, 1L);
        allocations.failWith = new IllegalStateException("database is down");
        FakeSource source = new FakeSource(
                new SeckillMessageSource.Delivery("msg-retry", reservation("V1", 9L)));

        worker.drain(source, 10);

        assertTrue(source.acknowledged.isEmpty(), "a dependency failure must stay for redelivery");
    }

    /**
     * Fails if a retry outcome lets the loop keep going.
     *
     * <p>A dependency that failed for one message will fail for the next, so
     * carrying on burns the whole batch on a dead database — and with a real
     * SimpleConsumer the in-flight message is handed back unchanged, so the
     * same message would be retried {@code batch} times in one poll.
     */
    @Test
    void drainStopsAtTheFirstRetry() throws Exception {
        allocations.issue(9L, 9113L, 1L);
        allocations.failWith = new IllegalStateException("database is down");
        FakeSource source = new FakeSource(
                new SeckillMessageSource.Delivery("msg-1", reservation("V1", 9L)),
                new SeckillMessageSource.Delivery("msg-2", reservation("V2", 9L)),
                new SeckillMessageSource.Delivery("msg-3", reservation("V3", 9L)));

        int handled = worker.drain(source, 10);

        assertEquals(1, handled, "the batch ends at the first dependency failure");
        assertEquals(1, source.released.size(), "and the message is handed back, not retried in place");
    }

    /**
     * Fails if the poison record keeps the raw body. The body carries a buyer's
     * order; only a digest and a length are stored so it can be found again
     * without the failure log becoming a second copy of it.
     */
    @Test
    void aPoisonRecordKeepsADigestNotTheBody() {
        byte[] body = "{\"not\":\"an envelope\"}".getBytes();

        worker.handle("msg-6", body);

        Record record = failures.records.get(0);
        assertEquals(RocketMqSeckillWorker.sha256(body), record.payloadSha());
        assertEquals(body.length, record.payloadLen());
        assertEquals("mall_seckill_orders_v2", record.topic());
    }

    // ---- message builders ----

    /** A policy-2 reservation exactly as Go publishes it. */
    static byte[] reservation(String voucher, long allocationId) {
        return reservationForActivity(voucher, allocationId, 1L);
    }

    static byte[] reservationForActivity(String voucher, long allocationId, long activityId) {
        String eventId = "seckill.reservation:" + voucher;
        String json = "{\"event_id\":\"" + eventId + "\","
                + "\"event_type\":\"seckill.reservation\","
                + "\"schema_version\":2,"
                + "\"aggregate_id\":\"" + voucher + "\","
                + "\"aggregate_version\":1,"
                + "\"occurred_at_ms\":1795771200123,"
                + "\"payload\":{"
                + "\"voucher\":\"" + voucher + "\","
                + "\"activity_id\":" + activityId + ","
                + "\"tenant_id\":2,"
                + "\"goods_id\":9113,"
                + "\"price_cent\":100,"
                + "\"face_cent\":200,"
                + "\"bonus_cent\":0,"
                + "\"item_type\":1,"
                + "\"created_ms\":1795771200123,"
                + "\"event_id\":\"" + eventId + "\","
                + "\"transport_version\":2,"
                + "\"policy_version\":2,"
                + "\"ordinary_price_cent\":200,"
                + "\"discount_deadline_ms\":1795774800123,"
                + "\"allocation_id\":" + allocationId + ","
                + "\"promotion_version\":1,"
                + "\"start_at_ms\":1795770000123,"
                + "\"end_at_ms\":1795774800123"
                + "}}";
        return json.getBytes();
    }

    static byte[] releaseRequested(String voucher, String reason) {
        String json = "{\"event_id\":\"seckill.reservation.release_requested:" + voucher + "\","
                + "\"event_type\":\"seckill.reservation.release_requested\","
                + "\"schema_version\":2,"
                + "\"aggregate_id\":\"" + voucher + "\","
                + "\"aggregate_version\":1,"
                + "\"occurred_at_ms\":1795771200123,"
                + "\"payload\":{\"reservation_id\":\"" + voucher + "\","
                + "\"reason\":\"" + reason + "\"}}";
        return json.getBytes();
    }

    static byte[] campaignEndRequested(long allocationId, long activityId, long promotionVersion) {
        String eventId = "seckill.campaign.end_requested:" + activityId + ":" + promotionVersion;
        String json = "{\"event_id\":\"" + eventId + "\","
                + "\"event_type\":\"seckill.campaign.end_requested\","
                + "\"schema_version\":2,"
                + "\"aggregate_id\":\"" + activityId + "\","
                + "\"aggregate_version\":" + promotionVersion + ","
                + "\"occurred_at_ms\":1795771200123,"
                + "\"payload\":{\"activity_id\":" + activityId + ","
                + "\"allocation_id\":" + allocationId + ","
                + "\"promotion_version\":" + promotionVersion + "}}";
        return json.getBytes();
    }

    static byte[] promotionPrepareRequested(long externalAllocationId, long activityId,
            long promotionVersion) {
        String eventId = "promotion.prepare:" + activityId + ":" + promotionVersion;
        String json = "{\"event_id\":\"" + eventId + "\","
                + "\"event_type\":\"promotion.prepare\","
                + "\"schema_version\":1,"
                + "\"aggregate_id\":\"" + activityId + "\","
                + "\"aggregate_version\":" + promotionVersion + ","
                + "\"occurred_at_ms\":1795771200123,"
                + "\"payload\":{\"schema_version\":1,"
                + "\"activity_id\":" + activityId + ","
                + "\"goods_id\":9113,"
                + "\"allocation_id\":" + externalAllocationId + ","
                + "\"allocation_source\":\"finite_goods\","
                + "\"quantity\":1,"
                + "\"ordinary_price_cent\":200,"
                + "\"seckill_price_cent\":100,"
                + "\"start_at_ms\":1795770000123,"
                + "\"end_at_ms\":1795774800123,"
                + "\"effective_deadline_ms\":1795774800123,"
                + "\"promotion_version\":" + promotionVersion + ","
                + "\"item_type\":1,"
                + "\"face_cent\":0,"
                + "\"bonus_cent\":0,"
                + "\"operator\":\"merchant\"}}";
        return json.getBytes();
    }

    // ---- fakes ----

    record Record(String topic, String messageId, String eventId, String payloadSha,
            int payloadLen, String reason) {
    }

    static final class RecordingFailures implements InboxFailureStore {
        final List<Record> records = new ArrayList<>();

        @Override
        public void record(String topic, String messageId, String eventId, String payloadSha,
                int payloadLen, String reason) {
            records.add(new Record(topic, messageId, eventId, payloadSha, payloadLen, reason));
        }
    }

    static final class RecordingAllocationCatalog implements SeckillAllocationCatalog {
        int prepares;
        long internalAllocationId = 99L;
        boolean mappingReady = true;

        @Override
        public long prepare(SeckillPromotionPrepareCommand command) {
            prepares++;
            return internalAllocationId;
        }

        @Override
        public long resolve(long activityId, long externalAllocationId) {
            if (!mappingReady) {
                throw new IllegalStateException("mapping is not ready");
            }
            return internalAllocationId;
        }
    }

    /** A source that delivers a fixed list, then nothing. */
    static final class FakeSource implements SeckillMessageSource {
        private final List<Delivery> deliveries;
        final Set<String> acknowledged = new HashSet<>();
        final Set<String> released = new HashSet<>();
        private int next;

        FakeSource(Delivery... deliveries) {
            this.deliveries = List.of(deliveries);
        }

        @Override
        public Delivery receive() {
            return next < deliveries.size() ? deliveries.get(next++) : null;
        }

        @Override
        public void acknowledge(Delivery delivery) {
            acknowledged.add(delivery.messageId());
        }

        @Override
        public void release(Delivery delivery) {
            released.add(delivery.messageId());
        }

        @Override
        public void close() {
        }
    }

    /** The allocation side of the seckill repository, with a real idempotency key. */
    static final class StubAllocations implements SeckillOrderRepository {
        final Map<Long, Allocation> allocations = new HashMap<>();
        final Map<String, Long> orders = new HashMap<>();
        final Map<Long, Long> held = new HashMap<>();
        final Map<String, Long> allocationForOrder = new HashMap<>();
        final Set<String> reservations = new HashSet<>();
        final Set<String> released = new HashSet<>();
        RuntimeException failWith;
        String failForReservation;
        int releases, closes;

        void issue(long allocationId, long skuId, long activityId) {
            allocations.put(allocationId,
                    new Allocation(allocationId, skuId, 10L, 0L, activityId));
        }

        @Override
        public Optional<Allocation> findAllocation(long allocationId) {
            return Optional.ofNullable(allocations.get(allocationId));
        }

        @Override
        public Optional<Long> findOrder(String reservationId) {
            return Optional.ofNullable(orders.get(reservationId));
        }

        @Override
        public Optional<Long> allocationOf(String reservationId) {
            return Optional.ofNullable(allocationForOrder.get(reservationId));
        }

        @Override
        public long quantityOf(String reservationId) {
            return 1L;
        }

        @Override
        public long reserveAndInsert(String reservationId, long allocationId, long quantity,
                long seckillPriceCents, long ordinaryPriceCents, long promotionVersion,
                long acceptedAtMillis) {
            if (failWith != null && (failForReservation == null
                    || failForReservation.equals(reservationId))) {
                throw failWith;
            }
            Long existing = orders.get(reservationId);
            if (existing != null) {
                return existing;
            }
            Allocation allocation = allocations.get(allocationId);
            long nextHeld = held.getOrDefault(allocationId, 0L) + quantity;
            if (nextHeld > allocation.quantity()) {
                throw new IllegalStateException("allocation " + allocationId + " is exhausted");
            }
            held.put(allocationId, nextHeld);
            reservations.add(reservationId);
            long orderId = orders.size() + 1L;
            orders.put(reservationId, orderId);
            allocationForOrder.put(reservationId, allocationId);
            return orderId;
        }

        @Override
        public boolean markReleased(String reservationId, long allocationId, long quantity) {
            releases++;
            return released.add(reservationId);
        }

        @Override
        public boolean isReleased(String reservationId) {
            return released.contains(reservationId);
        }

        @Override
        public long returnRemainder(long allocationId) {
            closes++;
            return 0L;
        }
    }
}
