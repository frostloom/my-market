package com.frostloom.market.trade.seckill;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.inventory.InventoryLedgerService;
import com.frostloom.market.trade.inventory.OwnerType;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Instant;
import java.time.Duration;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * The seckill boundary against a real MySQL.
 *
 * <p>The in-memory tests pin the rules; this class proves the authority. The
 * allocation's conditional update is what makes the last unit unsellable twice,
 * the reservation's unique key is what makes a redelivery one order, and the
 * campaign end returns the remainder through the ordinary ledger so
 * conservation still holds.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class SeckillPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static final long ACTIVITY = 9101L;
    private static final long TENANT = 920701L;

    private static InventoryLedgerService ledger;
    private static JdbcSeckillOrderStore store;
    private static SeckillOrderConsumer consumer;

    @BeforeAll
    static void setUp() throws Exception {
        apply("db/migration/V1__inventory.sql");
        apply("db/migration/V2__checkout_orders.sql");
        apply("db/migration/V3__payment_tasks.sql");
        apply("db/migration/V4__fulfillment.sql");
        apply("db/migration/V5__aftersale_refund.sql");
        apply("db/migration/V6__seckill_reservation.sql");
        apply("db/migration/V8__inventory_movement.sql");
        apply("db/migration/V14__seckill_item_snapshot.sql");
        apply("db/migration/V15__seckill_payment_lifecycle.sql");
        apply("db/migration/V16__seckill_release_resellable.sql");
        apply("db/migration/V17__seckill_refund.sql");
        apply("db/migration/V18__seckill_refund_execution.sql");
        ledger = new InventoryLedgerService(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        store = new JdbcSeckillOrderStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        consumer = new SeckillOrderConsumer(store);
    }

    @AfterAll
    static void tearDown() {
        ledger.close();
        store.close();
    }

    private SeckillReservationCommand command(long allocationId, String reservationId, long quantity) {
        long sku = store.findAllocation(allocationId).orElseThrow().skuId();
        return new SeckillReservationCommand(reservationId, TENANT, allocationId,
                new SeckillReservationSnapshot(ACTIVITY, sku, 1990L, 2990L, quantity,
                        Instant.parse("2026-12-06T09:00:00Z").toEpochMilli(),
                        Instant.parse("2026-12-06T11:00:00Z").toEpochMilli(),
                        Instant.parse("2026-12-06T09:30:00Z").toEpochMilli(), 3L));
    }

    /**
     * Fails if the reservation's unique key is missing. A redelivered command
     * must return the original order and leave the allocation's held count at
     * one unit.
     */
    @Test
    void aRedeliveredCommandReturnsOneOrder() {
        long allocation = seedAllocation(5, 6201L);

        long first = consumer.createOrder(command(allocation, "S20261206200100000001", 1));
        long replay = consumer.createOrder(command(allocation, "S20261206200100000001", 1));

        assertEquals(first, replay);
        assertEquals(1, store.held(allocation));
    }

    /**
     * Fails if prepare provisions a second allocation on replay or if Trade
     * uses Go's external allocation id directly.
     */
    @Test
    void promotionPrepareBindsOneExternalAllocationIdempotently() {
        long sku = 6801L;
        long activity = 9801L;
        long external = 7301L;
        ledger.stockIn(sku, 7, "catalog-seed", "catalog-seed-1");
        JdbcSeckillAllocationCatalog catalog = new JdbcSeckillAllocationCatalog(
                ledger, new DriverManagerDataSource(
                        MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword()));
        SeckillPromotionPrepareCommand command =
                new SeckillPromotionPrepareCommand(activity, external, sku, 7, 1);

        long first = catalog.prepare(command);
        long replay = catalog.prepare(command);

        assertEquals(first, replay);
        assertEquals(first, catalog.resolve(activity, external));
        assertEquals(activity, store.findAllocation(first).orElseThrow().activityId());
        assertEquals(7, ledger.allocated(sku));
        assertThrows(SeckillConflictException.class,
                () -> catalog.resolve(activity + 1, external));
    }

    /**
     * Fails if concurrent commands can take the last unit twice. Six commands
     * race for five units; exactly five succeed.
     */
    @Test
    void concurrentCommandsNeverOversellTheAllocation() throws Exception {
        long allocation = seedAllocation(5, 6202L);
        int racers = 6;
        ExecutorService pool = Executors.newFixedThreadPool(racers);
        CountDownLatch start = new CountDownLatch(1);
        AtomicInteger accepted = new AtomicInteger();
        List<Future<?>> futures = new ArrayList<>();
        try {
            for (int i = 0; i < racers; i++) {
                String reservation = "S2026120610000000" + (1000 + i);
                futures.add(pool.submit(() -> {
                    start.await();
                    try {
                        consumer.createOrder(command(allocation, reservation, 1));
                        accepted.incrementAndGet();
                    } catch (RuntimeException refused) {
                        // The allocation is exhausted.
                    }
                    return null;
                }));
            }
            start.countDown();
            for (Future<?> future : futures) {
                future.get(30, TimeUnit.SECONDS);
            }
        } finally {
            pool.shutdownNow();
        }

        assertEquals(5, accepted.get(), "exactly the allocation may be sold");
        assertEquals(5, store.held(allocation));
    }

    /**
     * Fails if a release returns the unit to ordinary stock during the campaign.
     * The unit goes back to the allocation, sellable again.
     */
    @Test
    void anActiveReleaseReturnsToTheAllocation() {
        long allocation = seedAllocation(5, 6203L);
        consumer.createOrder(command(allocation, "S20261206200300000001", 1));

        consumer.release("S20261206200300000001", "ACTIVE_CAMPAIGN");

        assertEquals(0, store.held(allocation));
        assertEquals(1, store.returned(allocation));
        assertTrue(store.isReleased("S20261206200300000001"));
    }

    /**
     * Fails if a second release credits the allocation twice. The released flag
     * is the deduplicator.
     */
    @Test
    void aSecondReleaseIsANoOp() {
        long allocation = seedAllocation(5, 6204L);
        consumer.createOrder(command(allocation, "S20261206200400000001", 1));
        consumer.release("S20261206200400000001", "ACTIVE_CAMPAIGN");
        consumer.release("S20261206200400000001", "ACTIVE_CAMPAIGN");

        assertEquals(1, store.returned(allocation), "one unit returned, not two");
    }

    @Test
    void anActiveCampaignCanResellAReleasedUnit() {
        long allocation = seedAllocation(1, 6208L);
        consumer.createOrder(command(allocation, "S20261206200800000001", 1));

        consumer.release("S20261206200800000001", "ACTIVE_CAMPAIGN");
        long replay = consumer.createOrder(command(allocation, "S20261206200800000002", 1));

        assertTrue(replay > 0);
        assertEquals(1, store.held(allocation), "the released unit is held by the new order");
        assertEquals(1, store.returned(allocation), "the release movement remains visible");
        assertTrue(store.findOrder("S20261206200800000001").isPresent());
        assertEquals(1, orderCount("S20261206200800000002"));
    }

    @Test
    void closingAfterAReleaseReturnsEveryUnsoldUnitOnce() {
        long allocation = seedAllocation(5, 6209L);
        long sku = 6000L + 6209L;
        consumer.createOrder(command(allocation, "S20261206200900000001", 1));
        consumer.createOrder(command(allocation, "S20261206200900000002", 2));
        consumer.release("S20261206200900000002", "ACTIVE_CAMPAIGN");

        long returned = consumer.closeCampaign(allocation, ACTIVITY);
        long replay = consumer.closeCampaign(allocation, ACTIVITY);

        assertEquals(4, returned);
        assertEquals(0, replay, "a closed campaign cannot return its remainder twice");
        assertEquals(4, ledger.available(sku));
        assertEquals(1, ledger.allocated(sku),
                "the still-live reservation remains in the campaign bucket");
        assertEquals(5, ledger.traceableTotal(sku));
    }

    @Test
    void aReleaseAfterCampaignCloseMovesTheHeldUnitToOrdinaryStock() {
        long allocation = seedAllocation(2, 6210L);
        long sku = 6000L + 6210L;
        String reservation = "S20261206201000000001";
        consumer.createOrder(command(allocation, reservation, 1));
        consumer.closeCampaign(allocation, ACTIVITY);

        consumer.release(reservation, "CAMPAIGN_ENDED");

        assertEquals(0, store.held(allocation));
        assertEquals(2, ledger.available(sku));
        assertEquals(0, ledger.allocated(sku));
        assertEquals(2, ledger.traceableTotal(sku));
    }

    @Test
    void aCampaignEndedReleaseClosesAndReturnsEveryUnit() {
        long allocation = seedAllocation(2, 6211L);
        long sku = 6000L + 6211L;
        String reservation = "S20261206201100000001";
        consumer.createOrder(command(allocation, reservation, 1));

        consumer.release(reservation, "CAMPAIGN_ENDED");

        assertEquals(0, store.held(allocation));
        assertEquals(2, ledger.available(sku));
        assertEquals(0, ledger.allocated(sku));
        assertEquals(2, ledger.traceableTotal(sku));
    }

    /**
     * Fails if the campaign end does not return the remainder through the
     * ordinary ledger. The allocation's unsold units become ordinary stock and
     * the conservation sum still holds.
     */
    @Test
    void theCampaignEndReturnsTheRemainderToOrdinaryStock() {
        long allocation = seedAllocation(5, 6205L);
        long sku = 6000L + 6205L;
        consumer.createOrder(command(allocation, "S20261206200500000001", 1));

        long returned = consumer.closeCampaign(allocation, ACTIVITY);

        assertEquals(4, returned);
        assertEquals(1, ledger.allocated(sku),
                "the sold unit stays held in the campaign's allocation until paid");
        assertEquals(5, ledger.traceableTotal(sku), "conservation holds");
        assertEquals(4, ledger.available(sku), "the remainder is ordinary again");
    }

    /**
     * Fails if a release for an unknown reservation touches the allocation. A
     * late release is a no-op.
     */
    @Test
    void aReleaseForAnUnknownReservationIsANoOp() {
        long allocation = seedAllocation(5, 6206L);

        consumer.release("S20261206100000009999", "ACTIVE_CAMPAIGN");

        assertEquals(0, store.held(allocation));
        assertEquals(0, store.returned(allocation));
    }

    /**
     * Fails if the allocation's CHECK lets held and returned overrun quantity.
     */
    @Test
    void theAllocationCannotOverrunItsQuantity() {
        long allocation = seedAllocation(2, 6207L);
        consumer.createOrder(command(allocation, "S20261206200700000001", 2));

        assertThrows(IllegalStateException.class,
                () -> consumer.createOrder(command(allocation, "S20261206200700000002", 1)));
        assertFalse(store.isReleased("S20261206200700000002"));
    }

    /**
     * Fails if the reserve and the insert are separate statements. Two
     * deliveries of one reservation arrive together; both must return the same
     * order and leave exactly one unit held, not two.
     */
    @Test
    void aConcurrentRedeliveryLeavesOneHeldUnit() throws Exception {
        for (int round = 0; round < 5; round++) {
            long allocation = seedAllocation(2, 6300L + round);
            String reservation = "S202612063" + round + "0000000001";
            ExecutorService pool = Executors.newFixedThreadPool(2);
            CountDownLatch start = new CountDownLatch(1);
            List<Future<Long>> futures = new ArrayList<>();
            try {
                for (int i = 0; i < 2; i++) {
                    futures.add(pool.submit(() -> {
                        start.await();
                        return consumer.createOrder(command(allocation, reservation, 1));
                    }));
                }
                start.countDown();
                long first = futures.get(0).get(30, TimeUnit.SECONDS);
                long second = futures.get(1).get(30, TimeUnit.SECONDS);
                assertEquals(first, second, "both deliveries return the one order");
            } finally {
                pool.shutdownNow();
            }
            assertEquals(1, store.held(allocation),
                    "round " + round + ": one reservation holds one unit");
            assertEquals(1, orderCount(reservation), "round " + round + ": one order");
        }
    }

    /**
     * Fails if the insert drops the snapshot Go froze at acceptance. The
     * prices, version and acceptance time are the accepted facts; a later
     * campaign edit must not change what the buyer accepted.
     */
    @Test
    void aSeckillOrderKeepsTheFrozenSnapshot() {
        long allocation = seedAllocation(5, 6310L);
        SeckillReservationCommand command = command(allocation, "S20261206319000000001", 2);

        long orderId = consumer.createOrder(command);

        long[] frozen = frozenColumns(orderId);
        assertEquals(command.snapshot().seckillPriceCents(), frozen[0], "seckill price");
        assertEquals(command.snapshot().ordinaryPriceCents(), frozen[1], "ordinary price");
        assertEquals(command.snapshot().promotionVersion(), frozen[2], "promotion version");
        assertEquals(command.snapshot().acceptedAtMillis(), frozen[3], "accepted at");
        assertEquals(TENANT, frozen[4], "buyer tenant");
    }

    /** Fails if Trade stores a credit reservation as a general item. */
    @Test
    void aCreditReservationKeepsFaceBonusAndItemType() {
        long allocation = seedAllocation(2, 6315L);
        SeckillReservationSnapshot snapshot = new SeckillReservationSnapshot(
                ACTIVITY, store.findAllocation(allocation).orElseThrow().skuId(),
                1990L, 2990L, 10_000L, 500L, 2, 1,
                Instant.parse("2026-12-06T09:00:00Z").toEpochMilli(),
                Instant.parse("2026-12-06T11:00:00Z").toEpochMilli(),
                Instant.parse("2026-12-06T09:30:00Z").toEpochMilli(), 3L);

        long orderId = consumer.createOrder(new SeckillReservationCommand(
                "S20261206319000000100", TENANT, allocation, snapshot));

        assertEquals(10_000L, itemColumn(orderId, "face_value_cent"));
        assertEquals(500L, itemColumn(orderId, "bonus_cent"));
        assertEquals(2L, itemColumn(orderId, "item_type"));
    }

    /**
     * Fails if the authority state is absent or expiry returns the held unit
     * twice. The row lock and released flag are the deduplicator.
     */
    @Test
    void expiryClosesAndReleasesTheReservationExactlyOnce() {
        long allocation = seedAllocation(5, 6320L);
        String reservation = "S20261206319000000099";
        consumer.createOrder(command(allocation, reservation, 1));

        SeckillOrderState created = store.findState(reservation).orElseThrow();
        assertEquals("created", created.status());
        assertEquals(3, created.kind());
        assertFalse(store.expireIfDue(reservation, Duration.ofMinutes(15)));

        ageReservation(reservation);
        assertTrue(store.expireIfDue(reservation, Duration.ofMinutes(15)));
        assertTrue(store.expireIfDue(reservation, Duration.ofMinutes(15)));

        assertEquals("closed", store.findState(reservation).orElseThrow().status());
        assertEquals("timeout", store.findState(reservation).orElseThrow().closedReason());
        assertEquals(0, store.held(allocation));
        assertEquals(1, store.returned(allocation));
    }

    /**
     * Stocks the SKU and allocates through the ledger, which is what actually
     * moves stock into the seckill bucket and creates the allocation row.
     */
    private static long seedAllocation(long quantity, long skuSuffix) {
        // Each test gets its own SKU so the ledger's buckets are not shared.
        long sku = 6000L + skuSuffix;
        ledger.stockIn(sku, quantity, "seed", "seed-" + skuSuffix);
        long allocation = ledger.allocateToSeckill(sku, quantity, "campaign-" + skuSuffix,
                "alloc-" + skuSuffix);
        store.setActivity(allocation, ACTIVITY);
        return allocation;
    }

    /** How many reservation rows exist for one reservation id (0 or 1). */
    private static long orderCount(String reservationId) {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement();
                java.sql.ResultSet rs = statement.executeQuery(
                        "SELECT COUNT(*) FROM seckill_reservation WHERE reservation_id = '"
                                + reservationId + "'")) {
            rs.next();
            return rs.getLong(1);
        } catch (SQLException failed) {
            throw new IllegalStateException(failed);
        }
    }

    private static void ageReservation(String reservationId) {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            statement.executeUpdate("UPDATE seckill_reservation"
                    + " SET created_at = DATE_SUB(CURRENT_TIMESTAMP, INTERVAL 16 MINUTE)"
                    + " WHERE reservation_id = '" + reservationId + "'");
        } catch (SQLException failed) {
            throw new IllegalStateException(failed);
        }
    }

    /** The snapshot columns of one reservation: buyer, seckill, ordinary, version, accepted. */
    private static long[] frozenColumns(long orderId) {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement();
                java.sql.ResultSet rs = statement.executeQuery(
                        "SELECT seckill_price_cent, ordinary_price_cent, promotion_version,"
                                + " accepted_at_ms, tenant_id FROM seckill_reservation WHERE order_id = "
                                + orderId)) {
            rs.next();
            return new long[] {rs.getLong(1), rs.getLong(2), rs.getLong(3), rs.getLong(4),
                    rs.getLong(5)};
        } catch (SQLException failed) {
            throw new IllegalStateException(failed);
        }
    }

    private static long itemColumn(long orderId, String column) {
        if (!java.util.Set.of("face_value_cent", "bonus_cent", "item_type").contains(column)) {
            throw new IllegalArgumentException("unexpected item column");
        }
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement();
                java.sql.ResultSet rs = statement.executeQuery(
                        "SELECT " + column + " FROM seckill_reservation WHERE order_id = "
                                + orderId)) {
            rs.next();
            return rs.getLong(1);
        } catch (SQLException failed) {
            throw new IllegalStateException(failed);
        }
    }

    private static void apply(String resource) throws IOException, SQLException {
        String sql;
        try (InputStream in = SeckillPersistenceTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            assertTrue(in != null, resource + " must be on the test classpath");
            sql = new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String part : splitStatements(sql)) {
                statement.execute(part);
            }
        }
    }

    static List<String> splitStatements(String sql) {
        List<String> statements = new ArrayList<>();
        StringBuilder current = new StringBuilder();
        boolean inString = false;
        boolean inLineComment = false;
        for (int i = 0; i < sql.length(); i++) {
            char c = sql.charAt(i);
            if (inLineComment) {
                if (c == '\n') {
                    inLineComment = false;
                    current.append(c);
                }
                continue;
            }
            if (!inString && c == '-' && i + 1 < sql.length() && sql.charAt(i + 1) == '-') {
                inLineComment = true;
                i++;
                continue;
            }
            if (c == '\'') {
                if (inString && i + 1 < sql.length() && sql.charAt(i + 1) == '\'') {
                    current.append("''");
                    i++;
                    continue;
                }
                inString = !inString;
            }
            if (c == ';' && !inString) {
                if (!current.toString().isBlank()) {
                    statements.add(current.toString());
                }
                current.setLength(0);
                continue;
            }
            current.append(c);
        }
        if (!current.toString().isBlank()) {
            statements.add(current.toString());
        }
        return statements;
    }
}
