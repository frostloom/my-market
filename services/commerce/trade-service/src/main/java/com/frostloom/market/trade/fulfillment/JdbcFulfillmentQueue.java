package com.frostloom.market.trade.fulfillment;

import java.sql.Timestamp;
import java.time.Instant;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * The operator's fulfilment queue, read from Trade's own task table.
 *
 * <p>A read, a join to the effect row for the carrier's reference, and one
 * conditional update. The update is the only write, and it is guarded on the
 * version the operator read: two operators clicking "retry" on one row must not
 * both revive it, and the second must see that its screen was stale rather than
 * quietly win.
 */
public final class JdbcFulfillmentQueue implements FulfillmentQueueRepository, AutoCloseable {

    /**
     * What an unresolved unit is.
     *
     * <p>DELIVERED, SHIPPED and CANCELLED are results: the buyer sees them and
     * there is nothing left to operate on. Everything else — READY,
     * EXECUTING, RESULT_UNKNOWN, FAILED — is work the queue still owns.
     */
    private static final String OPEN_STATES =
            "('READY', 'EXECUTING', 'RESULT_UNKNOWN', 'FAILED')";

    private static final String COLUMNS =
            "t.id, t.group_id, t.order_id, t.line_id, t.kind, t.quantity, t.amount_cents,"
                    + " t.state, t.attempts, t.version, t.next_run_at, t.lease_owner,"
                    + " t.lease_until, t.last_error, e.shipment_ref";

    private final JdbcTemplate jdbc;

    public JdbcFulfillmentQueue(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    public JdbcFulfillmentQueue(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own.
    }

    /**
     * Units for the operator's queue.
     *
     * <p>Oldest first, by the time the unit became due: the queue is a backlog,
     * and a row that has been waiting since yesterday is the one to look at
     * before the one that just failed. An unnamed state is the open set; a
     * named one is exactly that state.
     */
    @Override
    public List<FulfillmentUnit> queue(String state, int limit) {
        if (state == null || state.isBlank()) {
            return jdbc.query(
                    "SELECT " + COLUMNS + " FROM fulfillment_task t"
                            + " LEFT JOIN fulfillment_effect e ON e.task_id = t.id"
                            + " WHERE t.state IN " + OPEN_STATES
                            + " ORDER BY t.next_run_at, t.id LIMIT ?",
                    JdbcFulfillmentQueue::map, limit);
        }
        return jdbc.query(
                "SELECT " + COLUMNS + " FROM fulfillment_task t"
                        + " LEFT JOIN fulfillment_effect e ON e.task_id = t.id"
                        + " WHERE t.state = ? ORDER BY t.next_run_at, t.id LIMIT ?",
                JdbcFulfillmentQueue::map, state, limit);
    }

    @Override
    public Optional<FulfillmentUnit> find(long taskId) {
        List<FulfillmentUnit> rows = jdbc.query(
                "SELECT " + COLUMNS + " FROM fulfillment_task t"
                        + " LEFT JOIN fulfillment_effect e ON e.task_id = t.id"
                        + " WHERE t.id = ?",
                JdbcFulfillmentQueue::map, taskId);
        return rows.stream().findFirst();
    }

    /**
     * Puts a unit back at the head of the queue.
     *
     * <p>Guarded on the version the operator read and on the state still being
     * retryable. The state clause is not redundant with the version: an
     * operator whose screen showed FAILED must not revive a unit that has since
     * been delivered, even if a version happened to match. Clearing the lease
     * and the attempt count is what makes the retry a fresh budget; the last
     * error is kept, because the operator wants to see what failed last time.
     */
    @Override
    public boolean reopen(long taskId, long expectedVersion, Instant now) {
        int moved = jdbc.update(
                "UPDATE fulfillment_task SET state = 'READY', attempts = 0, next_run_at = ?,"
                        + " lease_owner = NULL, lease_until = NULL, version = version + 1"
                        + " WHERE id = ? AND version = ?"
                        + " AND state IN ('READY', 'RESULT_UNKNOWN', 'FAILED')",
                Timestamp.from(now), taskId, expectedVersion);
        return moved == 1;
    }

    private static FulfillmentUnit map(java.sql.ResultSet rs, int rowNum) throws java.sql.SQLException {
        Timestamp nextRunAt = rs.getTimestamp("next_run_at");
        Timestamp leaseUntil = rs.getTimestamp("lease_until");
        return new FulfillmentUnit(rs.getLong("id"), rs.getLong("group_id"),
                rs.getLong("order_id"), rs.getLong("line_id"), rs.getString("kind"),
                rs.getLong("quantity"), rs.getLong("amount_cents"), rs.getString("state"),
                rs.getInt("attempts"), rs.getLong("version"),
                nextRunAt == null ? null : nextRunAt.toInstant(),
                rs.getString("lease_owner"),
                leaseUntil == null ? null : leaseUntil.toInstant(),
                rs.getString("last_error"), rs.getString("shipment_ref"));
    }
}
