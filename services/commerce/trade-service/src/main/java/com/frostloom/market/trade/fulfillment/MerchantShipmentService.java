package com.frostloom.market.trade.fulfillment;

import java.time.Clock;
import java.time.Instant;
import java.util.List;
import java.util.NoSuchElementException;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * The merchant's own shipping: mark a parcel handed over, with its waybill.
 *
 * <p>The worker ships through a carrier adapter and marks the unit itself. When
 * no carrier is configured that adapter refuses, so a physical line sits READY
 * forever — the merchant, who physically hands the parcel to a courier, has no
 * way to say so. This service is that way, and it is deliberately the
 * merchant's: only a member of the line's shop may call it, and only for a
 * PHYSICAL unit that is still open.
 *
 * <p>It does not call a carrier. The merchant is stating a fact they performed,
 * and the waybill is the reference to trace it by. The write goes through the
 * same {@code completeShipped} the worker uses, so the state and the reference
 * still commit together and a retried command converges on the first result.
 */
public final class MerchantShipmentService implements MerchantShipping {

    private final FulfillmentTaskRepository tasks;
    private final JdbcTemplate jdbc;
    private final Clock clock;

    public MerchantShipmentService(FulfillmentTaskRepository tasks, DataSource dataSource,
            Clock clock) {
        this.tasks = tasks;
        this.jdbc = new JdbcTemplate(dataSource);
        this.clock = clock;
    }

    /**
     * Marks the line's parcel shipped with the merchant's waybill.
     *
     * <p>Refusals are specific, because each is a different screen to fix:
     * <ul>
     *   <li>the line is not the shop's — a 403, never an empty answer;
     *   <li>there is no fulfilment unit — a 404;
     *   <li>the unit is not PHYSICAL, already terminal, or another worker holds
     *       its lease — a 409, because the request is understood and the state
     *       is what refuses;
     *   <li>the waybill is blank — a 400.
     * </ul>
     */
    @Override
    public Shipped ship(String subjectId, long shopId, long orderId, long lineId,
            String trackingRef, long expectedVersion) {
        if (trackingRef == null || trackingRef.isBlank()) {
            throw new IllegalArgumentException("a shipment needs the carrier's waybill reference");
        }
        if (!isLineOfShop(orderId, lineId, shopId)) {
            throw new com.frostloom.market.trade.checkout.ForbiddenException(
                    "order " + orderId + " line " + lineId + " is not line of shop " + shopId);
        }
        FulfillmentTask task = jdbc.query(
                "SELECT id, state, version, kind FROM fulfillment_task"
                        + " WHERE order_id = ? AND line_id = ?",
                (rs, rowNum) -> new FulfillmentTask(rs.getLong("id"), 0L, orderId, lineId,
                        rs.getString("kind"), 0L, 0L, 0L, 0L, rs.getString("state"), 0,
                        rs.getLong("version")),
                orderId, lineId).stream().findFirst()
                .orElseThrow(() -> new NoSuchElementException(
                        "order " + orderId + " line " + lineId + " has no fulfilment task"));
        if (!"PHYSICAL".equals(task.kind())) {
            throw new IllegalStateException("order " + orderId + " line " + lineId
                    + " is a " + task.kind() + " unit; only a physical line ships");
        }
        if (!switch (task.state()) {
            case "READY", "FAILED", "RESULT_UNKNOWN" -> true;
            default -> false;
        }) {
            throw new IllegalStateException("order " + orderId + " line " + lineId + " is "
                    + task.state() + "; only an open physical unit can be shipped");
        }
        if (task.version() != expectedVersion) {
            throw new com.frostloom.market.merchant.OptimisticLockException(
                    "order " + orderId + " line " + lineId + " is at version " + task.version()
                            + ", merchant saw " + expectedVersion);
        }
        tasks.completeShipped(task.taskId(), expectedVersion, trackingRef);
        closeGroupIfDone(orderId, lineId);
        return new MerchantShipping.Shipped(task.taskId(), orderId, lineId, trackingRef, "SHIPPED");
    }

    /** Whether the line belongs to the shop; read from the line, never the body. */
    private boolean isLineOfShop(long orderId, long lineId, long shopId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM order_line WHERE id = ? AND checkout_id = ? AND shop_id = ?",
                Integer.class, lineId, orderId, shopId);
        return count != null && count > 0;
    }

    /**
     * Closes the group when this was its last open unit.
     *
     * <p>Mirrors the worker: a group is complete only when every unit has a
     * terminal result, and a merchant shipping the last parcel is that moment.
     */
    private void closeGroupIfDone(long orderId, long lineId) {
        List<Long> groups = jdbc.query(
                "SELECT group_id FROM fulfillment_task WHERE order_id = ? AND line_id = ?",
                (rs, rowNum) -> rs.getLong(1), orderId, lineId);
        if (groups.isEmpty()) {
            return;
        }
        long groupId = groups.get(0);
        if (tasks.openUnitsInGroup(groupId, 0L) == 0) {
            tasks.closeGroup(groupId);
        }
    }

    /** Unused clock hook kept for symmetry with the worker's timing. */
    public Instant now() {
        return clock.instant();
    }
}
