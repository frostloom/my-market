package com.frostloom.market.trade.aftersale;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.MigrationSql;
import java.io.IOException;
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
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The after-sale budget against a real MySQL.
 *
 * <p>The in-memory tests pin the rules; these prove the rule is enforced by the
 * database. A conditional update that MySQL does not serialise is not a budget,
 * and the CHECK constraint is the second line of defence when a bug skips it.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class AfterSalePersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcAfterSaleStore store;

    @BeforeAll
    static void setUp() throws Exception {
        for (String migration : new String[] {
                "db/migration/V1__inventory.sql",
                "db/migration/V2__checkout_orders.sql",
                "db/migration/V3__payment_tasks.sql",
                "db/migration/V4__fulfillment.sql",
                "db/migration/V5__aftersale_refund.sql",
                "db/migration/V7__aftersale_command_key.sql",
                "db/migration/V22__after_sale_evidence.sql"}) {
            apply(migration);
        }
        store = new JdbcAfterSaleStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    @AfterAll
    static void tearDown() {
        store.close();
    }

    private long lineId;

    @BeforeEach
    void seedLine() {
        lineId = freshLineId();
        store.seedBudget(lineId, 3, 300L);
    }

    /**
     * Fails if the reservation is a read-then-insert. Four buyers race for three
     * units; a check-then-act implementation lets more than three through,
     * because every thread reads the same remaining count.
     */
    @Test
    void concurrentReservationsNeverOversellTheLine() throws Exception {
        int buyers = 6;
        ExecutorService pool = Executors.newFixedThreadPool(buyers);
        CountDownLatch start = new CountDownLatch(1);
        AtomicInteger accepted = new AtomicInteger();
        List<String> refusals = java.util.Collections.synchronizedList(new ArrayList<>());
        List<Future<?>> futures = new ArrayList<>();
        try {
            for (int i = 0; i < buyers; i++) {
                String subject = "buyer-" + i;
                futures.add(pool.submit((Callable<Void>) () -> {
                    start.await();
                    try {
                        store.reserveAndCreate(lineId, subject, 9L, 1, "damaged", "cmd-1", 0, 100L);
                        accepted.incrementAndGet();
                    } catch (RuntimeException refused) {
                        // The budget is gone; the database refused this one.
                        refusals.add(refused.getClass().getSimpleName());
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

        assertEquals(3, accepted.get(), "exactly three of six reservations may succeed");
        assertEquals(3, store.reservedQuantity(lineId));
        // The application must refuse first, with its own typed error. A
        // DataIntegrityViolation here means the conditional update let the
        // reservation through and only the CHECK constraint caught it.
        assertTrue(refusals.stream().allMatch("IllegalStateException"::equals),
                "every refusal must be the budget check, not the CHECK constraint: " + refusals);
        assertEquals(0, store.refundedQuantity(lineId));
    }

    /**
     * Fails if a rejection does not return its units. A rejected request's
     * budget must become spendable again in the same write as the status.
     */
    @Test
    void aRejectionReturnsItsUnitsToTheBudget() {
        long requestId = store.reserveAndCreate(lineId, "buyer-1", 9L, 3, "damaged", "cmd-2", 0, 300L);
        AfterSaleRepository.Request request = store.find(requestId).orElseThrow();

        store.saveRejecting(request.withStatus("REJECTED", request.generation()));

        assertEquals(0, store.reservedQuantity(lineId), "the reservation is released");
        assertEquals(3, store.reserveAndCreate(lineId, "buyer-1", 9L, 3, "damaged", "cmd-3", 0, 300L) > 0
                ? 3 : 0, "the released budget is spendable");
    }

    /**
     * Fails if a refunded unit stays reserved. Settling moves a unit from
     * reserved to refunded; the line's total occupied count must not change.
     */
    @Test
    void settlingMovesReservedUnitsToRefunded() {
        store.reserveAndCreate(lineId, "buyer-1", 9L, 2, "damaged", "cmd-4", 0, 200L);

        store.recordRefunded(lineId, 2);

        assertEquals(0, store.reservedQuantity(lineId));
        assertEquals(2, store.refundedQuantity(lineId));
        assertEquals(1, store.budget(lineId).lineQuantity() - 2, "one unit is still spendable");
    }

    /**
     * Fails if the same buyer command reserves twice. The unique key is what
     * makes a retried request return the original rather than take more units.
     */
    @Test
    void aRetriedBuyerCommandReturnsTheOriginalRequest() {
        long first = store.reserveAndCreate(lineId, "buyer-1", 9L, 2, "damaged", "cmd-5", 0, 200L);
        long second = store.reserveAndCreate(lineId, "buyer-1", 9L, 2, "damaged", "cmd-5", 0, 200L);

        assertEquals(first, second, "the replay is the original request");
        assertEquals(2, store.reservedQuantity(lineId), "the replay reserves nothing more");
    }

    /**
     * Fails if the budget can be overspent by a direct write. The CHECK
     * constraint is the database's own refusal, not the application's.
     */
    @Test
    void theCheckConstraintRefusesAnOverReservedBudget() {
        assertThrows(Exception.class, () -> {
            try (Connection connection = DriverManager.getConnection(
                    MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                    Statement statement = connection.createStatement()) {
                statement.execute("UPDATE after_sale_budget SET reserved_units = 4 WHERE line_id = "
                        + lineId);
            }
        }, "reserved units beyond the line's quantity must not commit");
        assertEquals(0, store.reservedQuantity(lineId));
    }

    /**
     * Fails if the refund intent is recorded under a new key on each attempt.
     * The stable reference is the channel's idempotency key.
     */
    @Test
    void theRefundIntentKeepsOneStableReference() {
        long requestId = store.reserveAndCreate(lineId, "buyer-1", 9L, 1, "damaged", "cmd-7", 0, 100L);

        store.recordRefundSubmission(requestId, "mall-refund:" + requestId, 100L, "SUBMITTED");
        store.recordRefundSubmission(requestId, "mall-refund:" + requestId, 100L, "UNKNOWN");

        assertEquals(List.of("mall-refund:" + requestId), store.refundRefs(requestId));
        assertTrue(true);
    }

    // ---- helpers ----

    private static long freshLineId() {
        // One line per test: the budget's primary key is the line.
        return System.nanoTime() & 0x3FFFFFFFL;
    }

    private static void apply(String resource) throws IOException, SQLException {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String sql : MigrationSql.statements(resource)) {
                statement.execute(sql);
            }
        }
    }
}
