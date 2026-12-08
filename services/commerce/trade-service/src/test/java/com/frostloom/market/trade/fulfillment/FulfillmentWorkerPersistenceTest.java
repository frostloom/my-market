package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.MigrationSql;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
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
 * The fulfilment worker's durability: leasing, retry scheduling and isolation.
 *
 * <p>A message is a hint; the row is the authority. Two workers must not run the
 * same unit, a crashed worker's lease must expire so another can resume it, an
 * unknown outcome must come back on a backoff with the same reference, and a
 * poisoned unit must not stop the ones behind it.
 */
@Testcontainers
class FulfillmentWorkerPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcFulfillmentStore store;

    @BeforeAll
    static void migrate() throws Exception {
        for (String file : List.of(
                "db/migration/V1__inventory.sql",
                "db/migration/V2__checkout_orders.sql",
                "db/migration/V3__payment_tasks.sql",
                "db/migration/V4__fulfillment.sql",
                "db/migration/V11__fulfillment_lease.sql")) {
            try (Connection connection = open(); Statement statement = connection.createStatement()) {
                for (String sql : MigrationSql.split(read(file))) {
                    statement.execute(sql);
                }
            }
        }
        store = new JdbcFulfillmentStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    /** Fails if two workers can claim one unit. */
    @Test
    void onlyOneWorkerClaimsATask() {
        long taskId = newTask("credit-1");
        Instant now = Instant.parse("2026-12-07T10:00:00Z");

        boolean first = store.claim(taskId, "worker-a", now, now.plusSeconds(30));
        boolean second = store.claim(taskId, "worker-b", now, now.plusSeconds(30));

        assertTrue(first, "the first claimant gets the task");
        assertEquals(false, second, "a held lease must refuse a second claimant");
    }

    /** Fails if a crashed worker's lease never expires, stranding the unit. */
    @Test
    void anExpiredLeaseCanBeResumed() {
        long taskId = newTask("credit-2");
        Instant now = Instant.parse("2026-12-07T10:00:00Z");
        store.claim(taskId, "worker-a", now, now.plusSeconds(30));

        boolean resumed = store.claim(taskId, "worker-b", now.plusSeconds(31), now.plusSeconds(61));

        assertTrue(resumed, "an expired lease must be resumable, or a crash strands the unit");
    }

    /**
     * Fails if the sweep never hands out a crashed worker's unit.
     *
     * <p>This is the production path: the worker only ever claims rows that
     * {@code due()} returned, so a claim that can accept an expired lease is
     * useless unless the sweep also offers it. A unit left EXECUTING by a dead
     * process must reappear once its lease expires — and only then.
     */
    @Test
    void aCrashedWorkersUnitIsDueAgainAfterItsLeaseExpires() {
        long taskId = newTask("credit-7");
        Instant now = Instant.parse("2026-12-07T10:00:00Z");
        store.claim(taskId, "worker-a", now, now.plusSeconds(30));
        // The sweep's other condition is next_run_at <= now. schedule() stamps
        // that from the database clock — the real present — so a test pinned to
        // a fixed past instant only passes on the day it was written: the sweep
        // then sees a row due "tomorrow". Pin the due time to the test's clock,
        // leaving the lease untouched, so the assertion is about the lease.
        pinNextRunAt(taskId, now);

        assertEquals(0, store.due(now.plusSeconds(29), 10).stream()
                .filter(t -> t.taskId() == taskId).count(),
                "a live lease keeps the unit out of the sweep");
        assertEquals(1, store.due(now.plusSeconds(31), 10).stream()
                .filter(t -> t.taskId() == taskId).count(),
                "an expired lease puts the unit back in the sweep, or a crash strands it forever");
    }

    /** Fails if a retry is immediate and hot-loops on a broken dependency. */
    @Test
    void anUnknownOutcomeComesBackOnABackoff() {
        long taskId = newTask("credit-3");
        Instant now = Instant.parse("2026-12-07T10:00:00Z");
        store.claim(taskId, "worker-a", now, now.plusSeconds(30));

        store.reschedule(taskId, "worker-a", "billing timed out", now, now.plusSeconds(60));

        assertEquals(0, store.due(now, 10).stream().filter(t -> t.taskId() == taskId).count(),
                "a rescheduled unit is not due immediately");
        assertEquals(1, store.due(now.plusSeconds(60), 10).stream()
                .filter(t -> t.taskId() == taskId).count(), "it becomes due at the backoff moment");
    }

    /** Fails if a poison unit starves the batch. */
    @Test
    void aPoisonedUnitDoesNotBlockTheOthers() {
        long poison = newTask("credit-4");
        long healthy = newTask("credit-5");
        Instant now = Instant.parse("2026-12-07T10:00:00Z");

        // A worker can only fail a unit it holds: the failure is recorded by the
        // lease owner, so the sequence is claim-then-fail, as the worker runs it.
        store.claim(poison, "worker-a", now, now.plusSeconds(30));
        store.fail(poison, "worker-a", "billing refused", now);
        store.claim(healthy, "worker-b", now, now.plusSeconds(30));

        List<Long> due = store.due(now, 10).stream().map(FulfillmentTask::taskId).toList();
        assertTrue(!due.contains(poison), "a failed unit is terminal, not retried");
        assertTrue(!due.contains(healthy), "a claimed unit is not handed to a second worker");
    }

    /** Fails if a unit with no carrier is put on the unknown-outcome path. */
    @Test
    void aReleasedUnitStaysReadyAndIsNotDueImmediately() {
        long taskId = newTask("credit-6");
        Instant now = Instant.parse("2026-12-07T10:00:00Z");
        store.claim(taskId, "worker-a", now, now.plusSeconds(30));

        store.release(taskId, "worker-a", "no carrier is configured", now, now.plusSeconds(60));

        assertEquals("READY", store.state(taskId), "nothing happened, so the unit is still READY");
        assertEquals(0, store.due(now, 10).stream().filter(t -> t.taskId() == taskId).count(),
                "a released unit waits for its backoff instead of spinning the sweep");
        assertEquals(1, store.due(now.plusSeconds(60), 10).stream()
                .filter(t -> t.taskId() == taskId).count(), "it becomes due at the backoff moment");
    }

    /**
     * Sets a task's due time without touching its lease or state.
     *
     * <p>Only the sweep's clock needs pinning: {@code schedule()} stamps
     * {@code next_run_at} from the database, so a test whose "now" is a fixed
     * instant would otherwise depend on the wall clock staying behind it.
     */
    private static void pinNextRunAt(long taskId, Instant due) {
        try (Connection connection = open();
                java.sql.PreparedStatement statement = connection.prepareStatement(
                        "UPDATE fulfillment_task SET next_run_at = ? WHERE id = ?")) {
            statement.setTimestamp(1, java.sql.Timestamp.from(due));
            statement.setLong(2, taskId);
            statement.executeUpdate();
        } catch (SQLException e) {
            throw new IllegalStateException("pin next_run_at", e);
        }
    }

    private long newTask(String tag) {
        long group = store.freshOrderId();
        long line = store.freshCheckoutId();
        store.schedule(group, 50000L + group, line, "AI_CREDIT", 1, 100L, 0, 42L);
        return store.findByGroupAndLine(group, line);
    }

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    private static String read(String resource) throws Exception {
        try (var stream = FulfillmentWorkerPersistenceTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            if (stream == null) {
                throw new IllegalStateException("missing migration " + resource);
            }
            return new String(stream.readAllBytes(), java.nio.charset.StandardCharsets.UTF_8);
        }
    }
}
