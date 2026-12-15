package com.frostloom.market.trade.review;

import java.util.List;
import java.util.NoSuchElementException;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Delivery confirmations.
 *
 * <p>A parcel is {@code SHIPPED} when the carrier accepts it and
 * {@code DELIVERED} only when it is confirmed to have arrived. This is where
 * that second fact is written, and it is the fact a review's entitlement is
 * keyed by.
 *
 * <p>The confirm is a command: a redelivered carrier event carries the same key
 * and returns the original delivery, and the task's transition is conditional on
 * it still being {@code SHIPPED} so a late event cannot rewrite a cancelled
 * order. The delivery row and the task's terminal state commit together — a
 * delivery recorded against a task that never moved would make the two
 * disagree about whether the buyer has the goods.
 */
public final class JdbcDeliveryStore {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;
    private final com.frostloom.market.trade.analytics.TradeFactRecorder facts;
    private final java.time.Clock clock;

    public JdbcDeliveryStore(DataSource dataSource) {
        this(dataSource, com.frostloom.market.trade.analytics.TradeFactRecorder.none(),
                java.time.Clock.systemUTC());
    }

    public JdbcDeliveryStore(DataSource dataSource,
            com.frostloom.market.trade.analytics.TradeFactRecorder facts) {
        this(dataSource, facts, java.time.Clock.systemUTC());
    }

    public JdbcDeliveryStore(DataSource dataSource,
            com.frostloom.market.trade.analytics.TradeFactRecorder facts, java.time.Clock clock) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.transaction = new TransactionTemplate(new DataSourceTransactionManager(dataSource));
        this.facts = facts;
        this.clock = clock;
    }

    /** A confirmed delivery. */
    public record Delivery(long deliveryId, long orderId, long lineId, long taskId,
            String carrierRef) {
    }

    /**
     * Confirms receipt of one line's parcel.
     *
     * @param commandKey the caller's confirm command; a replay returns the original
     * @return the delivery, or empty when the line has no shipped parcel to confirm
     * @throws NoSuchElementException when the line does not exist for this buyer
     */
    public Optional<Delivery> confirm(String subjectId, long orderId, long lineId,
            String commandKey) {
        Optional<Delivery> replay = findDelivery(orderId, lineId, commandKey);
        if (replay.isPresent()) {
            return replay;
        }
        List<Task> tasks = jdbc.query(
                "SELECT t.id, t.state, e.shipment_ref, c.subject_id FROM fulfillment_task t"
                        + " JOIN checkout c ON c.id = t.order_id"
                        + " LEFT JOIN fulfillment_effect e ON e.task_id = t.id"
                        + " WHERE t.order_id = ? AND t.line_id = ?",
                (rs, rowNum) -> new Task(rs.getLong("id"), rs.getString("state"),
                        rs.getString("shipment_ref"), rs.getString("subject_id")),
                orderId, lineId);
        Task task = tasks.stream().findFirst()
                .orElseThrow(() -> new NoSuchElementException(
                        "no fulfilment for order " + orderId + " line " + lineId));
        if (!task.buyerSubjectId().equals(subjectId)) {
            throw new com.frostloom.market.trade.checkout.ForbiddenException(
                    "order " + orderId + " line " + lineId + " does not belong to " + subjectId);
        }
        if ("DELIVERED".equals(task.state())) {
            // Already delivered — by an earlier command whose key we do not
            // know, or before this table existed. The row is the authority.
            return findDelivery(orderId, lineId, null);
        }
        if (!"SHIPPED".equals(task.state())) {
            // Nothing is in transit: a READY or CANCELLED unit is not a parcel
            // the buyer can have received.
            return Optional.empty();
        }
        return transaction.execute(status -> {
            int moved = jdbc.update(
                    "UPDATE fulfillment_task SET state = 'DELIVERED', version = version + 1"
                            + " WHERE id = ? AND state = 'SHIPPED'",
                    task.taskId());
            if (moved == 0) {
                return Optional.<Delivery>empty();
            }
            KeyHolder keys = new GeneratedKeyHolder();
            jdbc.update(connection -> {
                var statement = connection.prepareStatement(
                        "INSERT INTO delivery (order_id, line_id, task_id, carrier_ref,"
                                + " confirmed_by, command_key) VALUES (?, ?, ?, ?, ?, ?)",
                        new String[] {"id"});
                statement.setLong(1, orderId);
                statement.setLong(2, lineId);
                statement.setLong(3, task.taskId());
                statement.setString(4, task.carrierRef() == null ? "" : task.carrierRef());
                statement.setString(5, subjectId);
                statement.setString(6, commandKey);
                return statement;
            }, keys);
            facts.fulfillmentCompleted(task.taskId(), clock.instant());
            return Optional.of(new Delivery(keys.getKey().longValue(), orderId, lineId,
                    task.taskId(), task.carrierRef() == null ? "" : task.carrierRef()));
        });
    }

    private Optional<Delivery> find(long deliveryId) {
        return jdbc.query(
                "SELECT id, order_id, line_id, task_id, carrier_ref FROM delivery WHERE id = ?",
                (rs, rowNum) -> new Delivery(rs.getLong("id"), rs.getLong("order_id"),
                        rs.getLong("line_id"), rs.getLong("task_id"), rs.getString("carrier_ref")),
                deliveryId).stream().findFirst();
    }

    /** The line's delivery, by command when one is named, otherwise any. */
    private Optional<Delivery> findDelivery(long orderId, long lineId, String commandKey) {
        List<Long> ids = commandKey == null
                ? jdbc.query("SELECT id FROM delivery WHERE order_id = ? AND line_id = ?",
                        (rs, rowNum) -> rs.getLong("id"), orderId, lineId)
                : jdbc.query("SELECT id FROM delivery WHERE order_id = ? AND line_id = ?"
                                + " AND command_key = ?",
                        (rs, rowNum) -> rs.getLong("id"), orderId, lineId, commandKey);
        return ids.stream().findFirst().flatMap(this::find);
    }

    private record Task(long taskId, String state, String carrierRef, String buyerSubjectId) {
    }
}
