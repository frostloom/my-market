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
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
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

    private static final Clock CLOCK =
            Clock.fixed(Instant.parse("2026-12-06T10:00:00Z"), ZoneOffset.UTC);
    private static final long ACTIVITY = 9101L;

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
        ledger = new InventoryLedgerService(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        store = new JdbcSeckillOrderStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        consumer = new SeckillOrderConsumer(store, CLOCK);
    }

    @AfterAll
    static void tearDown() {
        ledger.close();
        store.close();
    }

    private SeckillReservationCommand command(long allocationId, String reservationId, long quantity) {
        long sku = store.findAllocation(allocationId).orElseThrow().skuId();
        return new SeckillReservationCommand(reservationId, allocationId,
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
