package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.MigrationSql;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Instant;
import java.util.List;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The operator's queue against a real MySQL.
 *
 * <p>The unit tests pin the rules; this pins the SQL. A queue read that joined
 * the wrong way would drop a FAILED unit, a filter that compared the wrong
 * column would answer the wrong rows, and a reopen that forgot the version
 * guard would let two operators revive one unit — none of which a fake store
 * can catch.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class FulfillmentQueuePersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcFulfillmentQueue queue;

    /** Every seeded unit gets its own line; the unique key is on (order, line). */
    private static final java.util.concurrent.atomic.AtomicLong NEXT_LINE =
            new java.util.concurrent.atomic.AtomicLong(1);

    @BeforeAll
    static void migrate() throws Exception {
        for (String file : List.of(
                "db/migration/V1__inventory.sql",
                "db/migration/V2__checkout_orders.sql",
                "db/migration/V4__fulfillment.sql",
                "db/migration/V11__fulfillment_lease.sql")) {
            try (Connection connection = open(); Statement statement = connection.createStatement()) {
                for (String sql : MigrationSql.statements(file)) {
                    statement.execute(sql);
                }
            }
        }
        queue = new JdbcFulfillmentQueue(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    /**
     * Fails if the default queue shows a resolved unit. Delivered and shipped
     * rows are results the buyer already has; showing them buries the backlog.
     */
    @Test
    void theDefaultQueueIsUnresolvedUnits() {
        long open = task("READY");
        long failed = task("FAILED");
        long unknown = task("RESULT_UNKNOWN");
        long delivered = task("DELIVERED");
        long shipped = task("SHIPPED");

        List<Long> ids = queue.queue(null, 100).stream().map(FulfillmentUnit::taskId).toList();

        assertTrue(ids.containsAll(List.of(open, failed, unknown)));
        assertFalse(ids.contains(delivered), "a delivered grant is not work");
        assertFalse(ids.contains(shipped), "a shipped parcel is not work");
    }

    /**
     * Fails if a named state is not filtered exactly. The screen's tabs are
     * this filter, and "FAILED" that also returned RESULT_UNKNOWN would make
     * the two indistinguishable.
     */
    @Test
    void aNamedStateIsExact() {
        long failed = task("FAILED");
        long unknown = task("RESULT_UNKNOWN");

        List<Long> ids = queue.queue("FAILED", 100).stream().map(FulfillmentUnit::taskId).toList();

        assertTrue(ids.contains(failed));
        assertFalse(ids.contains(unknown));
        assertTrue(queue.queue("FAILED", 100).stream()
                .allMatch(u -> u.state().equals("FAILED")));
    }

    /**
     * Fails if the queue cannot say why a unit stopped. The operator's whole
     * question is "what went wrong"; a row without last_error answers nothing.
     */
    @Test
    void aUnitCarriesWhyItStopped() {
        long id = task("FAILED");

        FulfillmentUnit unit = queue.find(id).orElseThrow();

        assertEquals("boom", unit.lastError());
        assertEquals(3, unit.attempts());
        assertTrue(unit.retryable());
    }

    /**
     * Fails if the carrier's reference is not joined in. A shipped unit is
     * resolved and out of the default queue, but an operator looking at it by
     * id must still be able to trace the parcel.
     */
    @Test
    void aShippedUnitCarriesItsTrackingReference() throws SQLException {
        long id = task("SHIPPED");
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            statement.execute("INSERT INTO fulfillment_effect (task_id, shipment_ref)"
                    + " VALUES (" + id + ", 'SF1234567890')");
        }

        FulfillmentUnit unit = queue.find(id).orElseThrow();

        assertEquals("SF1234567890", unit.shipmentRef());
        assertFalse(unit.retryable(), "a shipped parcel must not be re-shipped");
    }

    /**
     * Fails if a reopen ignores the version. Two operators on one row must not
     * both revive it; the loser must see that its screen was stale.
     */
    @Test
    void aReopenIsGuardedOnTheVersion() {
        long id = task("FAILED");
        long version = queue.find(id).orElseThrow().version();

        assertTrue(queue.reopen(id, version, Instant.parse("2026-12-09T10:00:00Z")));
        assertFalse(queue.reopen(id, version, Instant.parse("2026-12-09T10:00:00Z")),
                "the second caller read a version that no longer exists");

        FulfillmentUnit revived = queue.find(id).orElseThrow();
        assertEquals("READY", revived.state());
        assertEquals(0, revived.attempts(), "a retry gives the unit a fresh budget");
        assertEquals(version + 1, revived.version());
    }

    /**
     * Fails if a reopen ignores the state. An operator whose screen showed
     * FAILED must not revive a unit that has since been delivered, even at a
     * matching version — the retry would be a second grant.
     */
    @Test
    void aResolvedUnitCannotBeReopened() {
        long id = task("DELIVERED");
        long version = queue.find(id).orElseThrow().version();

        assertFalse(queue.reopen(id, version, Instant.parse("2026-12-09T10:00:00Z")));
        assertEquals("DELIVERED", queue.find(id).orElseThrow().state());
    }

    /** Fails if the queue is not bounded; an operator asks for a page. */
    @Test
    void theQueueIsLimited() {
        for (int i = 0; i < 5; i++) {
            task("READY");
        }

        assertEquals(3, queue.queue(null, 3).size());
    }

    // ---- helpers ----

    /** Seeds one task in a named state, with a last error and three attempts. */
    private static long task(String state) {
        // The container is shared by the class, and (order_id, line_id) is
        // unique: each seeded unit needs its own line.
        long line = NEXT_LINE.getAndIncrement();
        try (Connection connection = open();
                java.sql.PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO fulfillment_task"
                                + " (group_id, order_id, line_id, kind, quantity, amount_cents, state,"
                                + " attempts, version, last_error)"
                                + " VALUES (1, 100, ?, 'AI_CREDIT', 1, 1990, ?, 3, 1, 'boom')",
                        Statement.RETURN_GENERATED_KEYS)) {
            insert.setLong(1, line);
            insert.setString(2, state);
            insert.executeUpdate();
            var keys = insert.getGeneratedKeys();
            keys.next();
            return keys.getLong(1);
        } catch (SQLException failure) {
            throw new IllegalStateException(failure);
        }
    }

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }
}
