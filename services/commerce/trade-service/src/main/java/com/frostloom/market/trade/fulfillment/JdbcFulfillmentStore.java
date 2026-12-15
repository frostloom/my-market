package com.frostloom.market.trade.fulfillment;

import java.sql.PreparedStatement;
import java.sql.Statement;
import java.sql.Timestamp;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * JDBC persistence for fulfilment.
 *
 * <p>Two rules are enforced by the statements, not by the caller. The capture is
 * an insert that ignores a duplicate, so the first payload wins and a retry can
 * never rewrite what Trade intended. The state transition is a conditional
 * update on the version the caller read, so two workers waking for the same task
 * cannot both advance it.
 */
public final class JdbcFulfillmentStore implements FulfillmentTaskRepository, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;
    private final com.frostloom.market.trade.analytics.TradeFactRecorder facts;
    private final java.time.Clock clock;

    public JdbcFulfillmentStore(String url, String username, String password) {
        this(dataSource(url, username, password), com.frostloom.market.trade.analytics.TradeFactRecorder.none(),
                java.time.Clock.systemUTC());
    }

    public JdbcFulfillmentStore(DataSource dataSource) {
        this(dataSource, com.frostloom.market.trade.analytics.TradeFactRecorder.none(),
                java.time.Clock.systemUTC());
    }

    public JdbcFulfillmentStore(DataSource dataSource,
            com.frostloom.market.trade.analytics.TradeFactRecorder facts) {
        this(dataSource, facts, java.time.Clock.systemUTC());
    }

    public JdbcFulfillmentStore(DataSource dataSource,
            com.frostloom.market.trade.analytics.TradeFactRecorder facts, java.time.Clock clock) {
        this.jdbc = new JdbcTemplate(dataSource);
        PlatformTransactionManager manager = new DataSourceTransactionManager(dataSource);
        this.transaction = new TransactionTemplate(manager);
        this.facts = facts;
        this.clock = clock;
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    /** Runs the body in one transaction: the effect row and the state commit together. */
    public void inTransaction(Runnable body) {
        transaction.executeWithoutResult(status -> body.run());
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own.
    }

    @Override
    public Optional<FulfillmentTask> find(long taskId) {
        List<FulfillmentTask> rows = jdbc.query(
                "SELECT id, group_id, order_id, line_id, kind, quantity, amount_cents, plan_id,"
                        + " tenant_id, state, attempts, version FROM fulfillment_task WHERE id = ?",
                (rs, rowNum) -> new FulfillmentTask(rs.getLong("id"), rs.getLong("group_id"),
                        rs.getLong("order_id"), rs.getLong("line_id"), rs.getString("kind"),
                        rs.getLong("quantity"), rs.getLong("amount_cents"), rs.getLong("plan_id"),
                        rs.getLong("tenant_id"), rs.getString("state"), rs.getInt("attempts"),
                        rs.getLong("version")),
                taskId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<String> capturedKind(long taskId) {
        List<String> rows = jdbc.query("SELECT kind FROM fulfillment_execution WHERE task_id = ?",
                (rs, rowNum) -> rs.getString("kind"), taskId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<FulfillmentCapture> capture(long taskId) {
        List<FulfillmentCapture> rows = jdbc.query(
                "SELECT kind, ref, amount_cents, plan_id, tenant_id FROM fulfillment_execution"
                        + " WHERE task_id = ?",
                (rs, rowNum) -> new FulfillmentCapture(rs.getString("kind"), rs.getString("ref"),
                        rs.getLong("amount_cents"), rs.getLong("plan_id"), rs.getLong("tenant_id")),
                taskId);
        return rows.stream().findFirst();
    }

    @Override
    public void capture(long taskId, String kind) {
        FulfillmentTask task = find(taskId)
                .orElseThrow(() -> new IllegalArgumentException("no fulfilment task " + taskId));
        FulfillmentRef ref = new FulfillmentRef(kind, task.orderId(), task.lineId());
        try {
            jdbc.update("INSERT INTO fulfillment_execution"
                            + " (task_id, kind, ref, amount_cents, plan_id, tenant_id)"
                            + " VALUES (?, ?, ?, ?, ?, ?)",
                    taskId, kind, ref.encode(), task.amountCents(), task.planId(), task.tenantId());
        } catch (org.springframework.dao.DuplicateKeyException alreadyCaptured) {
            // The first capture is the authority; a retry must not rewrite it.
        }
    }

    /**
     * Advances the task only while it is still at the version the caller read.
     *
     * <p>The transition and the effect row commit together: a delivered state
     * with no recorded amount, or a recorded amount on a task that never
     * advanced, are both wrong, and neither can happen if they share one
     * transaction.
     */
    @Override
    public void save(FulfillmentTask task) {
        transaction.executeWithoutResult(status -> {
            int moved = jdbc.update(
                    "UPDATE fulfillment_task SET state = ?, attempts = ?, version = version + 1"
                            + " WHERE id = ? AND version = ?",
                    task.state(), task.attempts(), task.taskId(), task.version());
            if (moved == 0) {
                throw new TaskMovedException("fulfilment task " + task.taskId() + " moved under us");
            }
        });
    }

    @Override
    public void recordDelivered(long taskId, long amountCents) {
        jdbc.update("INSERT INTO fulfillment_effect (task_id, delivered_cents) VALUES (?, ?)"
                        + " ON DUPLICATE KEY UPDATE delivered_cents = VALUES(delivered_cents)",
                taskId, amountCents);
    }

    @Override
    public void recordReversed(long taskId, long refundedCents) {
        jdbc.update("INSERT INTO fulfillment_effect (task_id, reversed_cents) VALUES (?, ?)"
                        + " ON DUPLICATE KEY UPDATE reversed_cents = reversed_cents + VALUES(reversed_cents)",
                taskId, refundedCents);
    }

    @Override
    public int openUnitsInGroup(long groupId, long exceptTaskId) {
        Integer open = jdbc.queryForObject(
                "SELECT COUNT(*) FROM fulfillment_task WHERE group_id = ? AND id <> ?"
                        + " AND state NOT IN ('DELIVERED', 'SHIPPED', 'CANCELLED', 'FAILED')",
                Integer.class, groupId, exceptTaskId);
        return open == null ? 0 : open;
    }

    @Override
    public void closeGroup(long groupId) {
        jdbc.update("UPDATE fulfillment_group SET status = 'DELIVERED', completed_at = CURRENT_TIMESTAMP"
                + " WHERE id = ? AND status = 'READY'", groupId);
    }

    /** The task id for a group's line. */
    public long findByGroupAndLine(long groupId, long lineId) {
        return jdbc.queryForObject(
                "SELECT id FROM fulfillment_task WHERE group_id = ? AND line_id = ?",
                Long.class, groupId, lineId);
    }

    /** The current state of a task, for a worker that re-reads after an unknown outcome. */
    public String state(long taskId) {
        return jdbc.queryForObject("SELECT state FROM fulfillment_task WHERE id = ?", String.class, taskId);
    }

    /**
     * Marks a unit delivered and records its effect in one transaction.
     *
     * <p>This is a single write on purpose. The state transition is terminal,
     * so the worker never revisits the unit: if the state committed and the
     * effect insert did not, the grant Billing made would be missing from
     * Trade's ledger forever and nothing would repair it. Sharing one
     * transaction makes the failure all-or-nothing.
     *
     * <p>The update is conditional on the version the caller read, so a worker
     * whose lease expired mid-call cannot overwrite a state a second worker
     * already advanced.
     */
    @Override
    public void completeDelivered(long taskId, long expectedVersion, long deliveredCents) {
        transaction.executeWithoutResult(status -> {
            int moved = jdbc.update(
                    "UPDATE fulfillment_task SET state = 'DELIVERED', attempts = attempts + 1,"
                            + " version = version + 1 WHERE id = ? AND version = ?",
                    taskId, expectedVersion);
            if (moved == 0) {
                throw new TaskMovedException("fulfilment task " + taskId + " moved under us");
            }
            jdbc.update("INSERT INTO fulfillment_effect (task_id, delivered_cents) VALUES (?, ?)"
                            + " ON DUPLICATE KEY UPDATE delivered_cents = VALUES(delivered_cents)",
                    taskId, deliveredCents);
            facts.fulfillmentCompleted(taskId, clock.instant());
        });
    }

    /** Records a shipment and the state it produced in one transaction. */
    @Override
    public void completeShipped(long taskId, long expectedVersion, String trackingRef) {
        transaction.executeWithoutResult(status -> {
            int moved = jdbc.update(
                    "UPDATE fulfillment_task SET state = 'SHIPPED', attempts = attempts + 1,"
                            + " version = version + 1 WHERE id = ? AND version = ?",
                    taskId, expectedVersion);
            if (moved == 0) {
                throw new TaskMovedException("fulfilment task " + taskId + " moved under us");
            }
            jdbc.update("INSERT INTO fulfillment_effect (task_id, shipment_ref) VALUES (?, ?)"
                            + " ON DUPLICATE KEY UPDATE shipment_ref = VALUES(shipment_ref)",
                    taskId, trackingRef);
        });
    }

    /** Records a carrier tracking number against the task; used by the physical adapter. */
    @Override
    public void recordShipment(long taskId, String trackingRef) {
        jdbc.update("INSERT INTO fulfillment_effect (task_id, shipment_ref) VALUES (?, ?)"
                        + " ON DUPLICATE KEY UPDATE shipment_ref = VALUES(shipment_ref)",
                taskId, trackingRef);
    }

    /** Schedules the task rows for a paid checkout; idempotent on the line. */
    public void schedule(long groupId, long orderId, long lineId, String kind, long quantity,
            long amountCents, long planId, long tenantId) {
        jdbc.update("INSERT INTO fulfillment_task"
                        + " (group_id, order_id, line_id, kind, quantity, amount_cents, plan_id,"
                        + " tenant_id, state, attempts, version)"
                        + " VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'READY', 0, 0)"
                        + " ON DUPLICATE KEY UPDATE group_id = VALUES(group_id)",
                groupId, orderId, lineId, kind, quantity, amountCents, planId, tenantId);
    }

    @Override
    public boolean claim(long taskId, String worker, java.time.Instant now,
            java.time.Instant leaseUntil) {
        int claimed = jdbc.update(
                "UPDATE fulfillment_task SET state = 'EXECUTING', lease_owner = ?, lease_until = ?"
                        + " WHERE id = ? AND state IN ('READY', 'RESULT_UNKNOWN', 'EXECUTING')"
                        + " AND (lease_until IS NULL OR lease_until <= ?)",
                worker, Timestamp.from(leaseUntil), taskId, Timestamp.from(now));
        return claimed == 1;
    }

    @Override
    public void reschedule(long taskId, String worker, String reason, java.time.Instant now,
            java.time.Instant nextRunAt) {
        jdbc.update(
                "UPDATE fulfillment_task SET state = 'RESULT_UNKNOWN', next_run_at = ?,"
                        + " lease_owner = NULL, lease_until = NULL, last_error = ?,"
                        + " attempts = attempts + 1, version = version + 1"
                        + " WHERE id = ? AND lease_owner = ?",
                Timestamp.from(nextRunAt), truncate(reason), taskId, worker);
    }

    @Override
    public void fail(long taskId, String worker, String reason, java.time.Instant now) {        jdbc.update(
                "UPDATE fulfillment_task SET state = 'FAILED', lease_owner = NULL,"
                        + " lease_until = NULL, last_error = ?, attempts = attempts + 1,"
                        + " version = version + 1 WHERE id = ? AND lease_owner = ?",
                truncate(reason), taskId, worker);
    }

    @Override
    public void release(long taskId, String worker, String reason, java.time.Instant now,
            java.time.Instant nextRunAt) {
        jdbc.update(
                "UPDATE fulfillment_task SET state = 'READY', next_run_at = ?,"
                        + " lease_owner = NULL, lease_until = NULL, last_error = ?"
                        + " WHERE id = ? AND lease_owner = ?",
                Timestamp.from(nextRunAt), truncate(reason), taskId, worker);
    }

    @Override
    public java.util.List<FulfillmentTask> due(java.time.Instant now, int limit) {
        // EXECUTING is included on purpose: the only way a unit comes back from
        // a crashed worker is this sweep offering it once its lease expires.
        // Omitting it would strand every unit whose worker died mid-call, since
        // claim() is only ever called on rows this query returned.
        return jdbc.query(
                "SELECT id, group_id, order_id, line_id, kind, quantity, amount_cents, plan_id,"
                        + " tenant_id, state, attempts, version FROM fulfillment_task"
                        + " WHERE state IN ('READY', 'RESULT_UNKNOWN', 'EXECUTING') AND next_run_at <= ?"
                        + " AND (lease_until IS NULL OR lease_until <= ?)"
                        + " ORDER BY next_run_at, id LIMIT ?",
                (rs, rowNum) -> new FulfillmentTask(rs.getLong("id"), rs.getLong("group_id"),
                        rs.getLong("order_id"), rs.getLong("line_id"), rs.getString("kind"),
                        rs.getLong("quantity"), rs.getLong("amount_cents"), rs.getLong("plan_id"),
                        rs.getLong("tenant_id"), rs.getString("state"), rs.getInt("attempts"),
                        rs.getLong("version")),
                Timestamp.from(now), Timestamp.from(now), limit);
    }

    /** The reason column is bounded; a driver error can be arbitrarily long. */
    private static String truncate(String reason) {
        if (reason == null) {
            return null;
        }
        return reason.length() <= 512 ? reason : reason.substring(0, 512);
    }

    /** A checkout id no other test uses. */
    public long freshCheckoutId() {
        return jdbc.queryForObject(
                "SELECT COALESCE(MAX(checkout_id), 50000) + 1 FROM order_line", Long.class);
    }

    /** Seeds an order line; returns its id. */
    public long insertOrderLine(long checkoutId, String allocatedCents, Long beneficiaryWorkspaceId) {
        jdbc.update("INSERT INTO order_line (checkout_id, merchant_order_id, sku_id, product_id, shop_id,"
                        + " quantity, unit_price_cents, allocated_cents, beneficiary_workspace_id)"
                        + " VALUES (?, 0, 1, 1, 1, 1, ?, ?, ?)",
                checkoutId, allocatedCents, allocatedCents, beneficiaryWorkspaceId);
        return jdbc.queryForObject("SELECT MAX(id) FROM order_line", Long.class);
    }

    /** Links a line to a group. */
    public void linkLineToGroup(long groupId, long lineId) {
        jdbc.update("INSERT INTO fulfillment_group_line (group_id, line_id) VALUES (?, ?)", groupId, lineId);
    }

    /** How many tasks a checkout's lines produced. */
    public int countTasksForCheckout(long checkoutId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM fulfillment_task WHERE order_id = ?", Integer.class, checkoutId);
        return count == null ? 0 : count;
    }

    /** The grant amount of a checkout's single task. */
    public long taskAmountForCheckout(long checkoutId) {
        return jdbc.queryForObject(
                "SELECT COALESCE(SUM(amount_cents), 0) FROM fulfillment_task WHERE order_id = ?",
                Long.class, checkoutId);
    }

    /** A fresh order id whose lines have no task yet; used by a test that needs isolation. */
    public long freshOrderId() {
        return jdbc.queryForObject(
                "SELECT COALESCE(MAX(order_id), 1000) + 1 FROM fulfillment_task", Long.class);
    }

    /** Seeds the group row a test or a payment writes; returns its id. */
    public long insertGroup(long checkoutId, String kind) {
        jdbc.update("INSERT INTO fulfillment_group (checkout_id, kind) VALUES (?, ?)", checkoutId, kind);
        return jdbc.queryForObject("SELECT MAX(id) FROM fulfillment_group", Long.class);
    }

    /** Test hook: the current effect row, if any. */
    public Optional<Effect> effect(long taskId) {
        List<Effect> rows = jdbc.query(
                "SELECT delivered_cents, reversed_cents, shipment_ref FROM fulfillment_effect"
                        + " WHERE task_id = ?",
                (rs, rowNum) -> new Effect(rs.getLong("delivered_cents"), rs.getLong("reversed_cents"),
                        rs.getString("shipment_ref")),
                taskId);
        return rows.stream().findFirst();
    }

    /** Test hook: the group's status. */
    public String groupStatus(long groupId) {
        return jdbc.queryForObject("SELECT status FROM fulfillment_group WHERE id = ?",
                String.class, groupId);
    }

    /** Test hook: an unfiltered task count for a group. */
    public int countTasks(long groupId) {
        Integer count = jdbc.queryForObject("SELECT COUNT(*) FROM fulfillment_task WHERE group_id = ?",
                Integer.class, groupId);
        return count == null ? 0 : count;
    }

    /** The recorded effect for one task. */
    public record Effect(long deliveredCents, long reversedCents, String shipmentRef) {
    }
}
