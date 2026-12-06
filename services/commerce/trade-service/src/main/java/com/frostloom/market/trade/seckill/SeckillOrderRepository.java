package com.frostloom.market.trade.seckill;

import java.util.Optional;

/**
 * Trade's side of the seckill boundary.
 *
 * <p>The allocation is Trade's authority: Go may only use stock named by an
 * allocation row, and a reservation that would take more than the allocation's
 * remaining quantity is refused here. The order is unique on the reservation
 * id, so a redelivered command reads back the original order.
 */
public interface SeckillOrderRepository {

    Optional<Allocation> findAllocation(long allocationId);

    /** Takes quantity from the allocation's remaining stock; false when it cannot. */
    boolean reserveFromAllocation(long allocationId, long quantity);

    Optional<Long> findOrder(String reservationId);

    /** The allocation the reservation's order was taken from. */
    Optional<Long> allocationOf(String reservationId);

    /** The quantity the reservation's order took. */
    long quantityOf(String reservationId);

    long insertOrder(String reservationId, long allocationId, long quantity);

    /** Marks the reservation released; false when it was already released. */
    boolean markReleased(String reservationId, long allocationId, long quantity);

    boolean isReleased(String reservationId);

    /** Returns everything never held back to ordinary stock; the returned quantity. */
    long returnRemainder(long allocationId);

    /** One allocation row: what was allocated, what is held, what came back. */
    record Allocation(long allocationId, long skuId, long quantity, long held, long activityId) {
    }
}
