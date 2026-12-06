package com.frostloom.market.trade.inventory;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.Callable;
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
 * The authoritative inventory ledger, against a real MySQL.
 *
 * <p>Conservation is the whole point of this class: stock may move between
 * {@code ordinary_available}, {@code seckill_allocated}, {@code order_reserved}
 * and {@code sold}, but the total must never change. A test against an in-memory
 * double would not prove the conditional update the real database performs, so
 * these run on MySQL with real concurrent connections.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class InventoryLedgerTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static InventoryLedgerService ledger;

    @BeforeAll
    static void setUp() throws Exception {
        applyMigration();
        ledger = new InventoryLedgerService(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    @AfterAll
    static void tearDown() {
        ledger.close();
    }

    private static void applyMigration() throws IOException, SQLException {
        String sql = read("db/migration/V1__inventory.sql") + "\n"
                + read("db/migration/V8__inventory_movement.sql");
        // Strip line comments before splitting on ';'. A ';' inside a comment
        // would otherwise split a statement in half, and MySQL rejects the
        // fragment that follows.
        StringBuilder withoutComments = new StringBuilder();
        for (String line : sql.split("\n")) {
            int marker = line.indexOf("--");
            withoutComments.append(marker >= 0 ? line.substring(0, marker) : line).append('\n');
        }
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String part : withoutComments.toString().split(";")) {
                if (!part.isBlank()) {
                    statement.execute(part);
                }
            }
        }
    }

    private static String read(String resource) throws IOException {
        try (InputStream in = InventoryLedgerTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            assertTrue(in != null, resource + " must be on the test classpath");
            return new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
    }

    /**
     * Fails if the reserve path reads then writes without a conditional update.
     *
     * <p>Eleven buyers race for ten units. A check-then-act implementation lets
     * more than ten through, because every thread reads the same available
     * count before any of them writes. Exactly ten must succeed and the
     * available count must land on zero.
     */
    @Test
    void concurrentReserveNeverOversells() throws Exception {
        long sku = 1001L;
        ledger.stockIn(sku, 10, "seed", "seed-1001");

        int buyers = 11;
        ExecutorService pool = Executors.newFixedThreadPool(buyers);
        CountDownLatch start = new CountDownLatch(1);
        AtomicInteger succeeded = new AtomicInteger();
        List<Future<?>> futures = new ArrayList<>();
        try {
            for (int i = 0; i < buyers; i++) {
                String idem = "buyer-" + i;
                long buyerId = i;
                futures.add(pool.submit((Callable<Void>) () -> {
                    start.await();
                    try {
                        ledger.reserve(sku, 1, OwnerType.CUSTOMER, buyerId, idem);
                        succeeded.incrementAndGet();
                    } catch (InsufficientStockException expected) {
                        // The eleventh buyer loses the race; that is the point.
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

        assertEquals(10, succeeded.get(), "exactly ten of eleven concurrent reservations must succeed");
        assertEquals(0, ledger.available(sku), "available stock must land on zero, never negative");
        assertEquals(10, ledger.reserved(sku), "the ten successful reservations must be recorded as reserved");
        assertEquals(10, ledger.traceableTotal(sku), "conservation: the total must not change");
    }

    /**
     * Fails if the idempotency key is not enforced: a retried reserve must
     * return the original reservation, not take a second unit.
     */
    @Test
    void repeatedIdemKeyReturnsTheOriginalReservation() {
        long sku = 1002L;
        ledger.stockIn(sku, 5, "seed", "seed-1002");

        long first = ledger.reserve(sku, 2, OwnerType.CUSTOMER, 1, "retry-me");
        long second = ledger.reserve(sku, 2, OwnerType.CUSTOMER, 1, "retry-me");

        assertEquals(first, second, "a replay must return the original reservation id");
        assertEquals(3, ledger.available(sku), "a replay must not take a second unit");
    }

    /**
     * Fails if commit moves stock twice: a committed reservation must not be
     * committed again.
     */
    @Test
    void commitIsIdempotentByVersion() {
        long sku = 1003L;
        ledger.stockIn(sku, 4, "seed", "seed-1003");
        long reservation = ledger.reserve(sku, 4, OwnerType.CUSTOMER, 1, "commit-once");

        long version = ledger.reservationVersion(reservation);
        ledger.commit(reservation, version);

        assertEquals(4, ledger.sold(sku));
        assertEquals(0, ledger.reserved(sku));
        assertThrows(OptimisticLockException.class,
                () -> ledger.commit(reservation, version),
                "a second commit at the old version must be refused");
        assertEquals(4, ledger.sold(sku), "the refused commit must not move stock again");
    }

    /**
     * Fails if release and commit can both win: whichever runs first decides,
     * and the loser is refused rather than returning stock that was sold.
     */
    @Test
    void commitAndReleaseRaceIsRefusedForTheLoser() {
        long sku = 1004L;
        ledger.stockIn(sku, 3, "seed", "seed-1004");
        long reservation = ledger.reserve(sku, 3, OwnerType.CUSTOMER, 1, "race");
        long version = ledger.reservationVersion(reservation);

        ledger.release(reservation, version, "buyer cancelled");

        assertEquals(3, ledger.available(sku), "release must return the units to available");
        assertEquals(0, ledger.reserved(sku));
        assertThrows(OptimisticLockException.class, () -> ledger.commit(reservation, version));
        assertEquals(0, ledger.sold(sku), "a commit after release must not sell anything");
    }

    /**
     * Fails if allocation is not capped by available stock, or if the same
     * campaign can be allocated twice for one SKU under one idempotency key.
     */
    @Test
    void allocationIsCappedAndIdempotent() {
        long sku = 1005L;
        ledger.stockIn(sku, 10, "seed", "seed-1005");

        long allocation = ledger.allocateToSeckill(sku, 6, "campaign-a", "alloc-a");
        long replay = ledger.allocateToSeckill(sku, 6, "campaign-a", "alloc-a");
        assertEquals(allocation, replay, "a replayed allocation must not take more stock");
        assertEquals(4, ledger.available(sku));
        assertEquals(6, ledger.allocated(sku));

        assertThrows(InsufficientStockException.class,
                () -> ledger.allocateToSeckill(sku, 5, "campaign-b", "alloc-b"),
                "an allocation larger than available must be refused");
    }

    /**
     * Fails if returning more than was allocated is accepted, or if a returned
     * allocation can be returned twice.
     */
    @Test
    void returnAllocationIsBoundedAndIdempotent() {
        long sku = 1006L;
        ledger.stockIn(sku, 10, "seed", "seed-1006");
        long allocation = ledger.allocateToSeckill(sku, 6, "campaign-c", "alloc-c");

        ledger.returnAllocation(allocation, 4, "return-1");
        assertEquals(8, ledger.available(sku));
        assertEquals(2, ledger.allocated(sku));

        assertThrows(InsufficientStockException.class,
                () -> ledger.returnAllocation(allocation, 3, "return-2"),
                "returning more than remains allocated must be refused");
        assertEquals(2, ledger.allocated(sku));

        ledger.returnAllocation(allocation, 2, "return-3");
        assertEquals(10, ledger.available(sku));
        assertEquals(0, ledger.allocated(sku));
        assertEquals(10, ledger.traceableTotal(sku));
    }

    /**
     * Fails if a retried goods receipt doubles the stock. The idempotency key
     * is the receipt's identity: the same receipt delivered twice is one
     * movement, not two.
     */
    @Test
    void aReplayedStockInDoesNotDoubleTheStock() {
        long sku = 1008L;

        ledger.stockIn(sku, 5, "receipt", "receipt-1008");
        ledger.stockIn(sku, 5, "receipt", "receipt-1008");

        assertEquals(5, ledger.available(sku), "the same receipt must move stock once");
        assertEquals(5, ledger.traceableTotal(sku));
    }

    /**
     * Fails if a retried return credits the allocation twice. A retried return
     * with the same key is the same command; only the first one moves stock.
     */
    @Test
    void aReplayedReturnDoesNotDoubleTheReturn() {
        long sku = 1009L;
        ledger.stockIn(sku, 10, "seed", "seed-1009");
        long allocation = ledger.allocateToSeckill(sku, 6, "campaign-d", "alloc-d");

        ledger.returnAllocation(allocation, 4, "return-d1");
        ledger.returnAllocation(allocation, 4, "return-d1");

        assertEquals(8, ledger.available(sku), "one return of four, not two");
        assertEquals(2, ledger.allocated(sku));
        assertEquals(10, ledger.traceableTotal(sku));
    }

    /**
     * Fails if the ledger accepts a negative or zero quantity anywhere. A
     * negative reserve would be a disguised stock-in that bypasses the reason
     * and the audit trail.
     */
    @Test
    void quantitiesMustBePositive() {
        long sku = 1007L;
        ledger.stockIn(sku, 1, "seed", "seed-1007");

        assertThrows(IllegalArgumentException.class,
                () -> ledger.reserve(sku, 0, OwnerType.CUSTOMER, 1, "zero"));
        assertThrows(IllegalArgumentException.class,
                () -> ledger.reserve(sku, -1, OwnerType.CUSTOMER, 1, "negative"));
    }
}
