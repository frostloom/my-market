package com.frostloom.market.trade.seckill;

import java.util.Optional;
import java.time.Duration;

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

    Optional<Long> findOrder(String reservationId);

    /** The allocation the reservation's order was taken from. */
    Optional<Long> allocationOf(String reservationId);

    /** The quantity the reservation's order took. */
    long quantityOf(String reservationId);

    /**
     * Takes the allocation's stock and inserts the reservation in one
     * transaction, with the accepted snapshot.
     *
     * <p>It is one call because it must be one transaction: a reserve that
     * commits before a losing duplicate insert leaves the allocation holding a
     * unit no order owns. A duplicate returns the existing order and leaves the
     * allocation untouched.
     */
    long reserveAndInsert(String reservationId, long allocationId, long quantity,
            long seckillPriceCents, long ordinaryPriceCents, long promotionVersion,
            long acceptedAtMillis);

    /** Persists the complete accepted item snapshot. Older doubles delegate. */
    default long reserveAndInsert(String reservationId, long allocationId,
            SeckillReservationSnapshot snapshot) {
        return reserveAndInsert(reservationId, 0, allocationId, snapshot);
    }

    /** Persists the buyer tenant alongside the accepted snapshot. */
    default long reserveAndInsert(String reservationId, long tenantId, long allocationId,
            SeckillReservationSnapshot snapshot) {
        return reserveAndInsert(reservationId, allocationId, snapshot.quantity(),
                snapshot.seckillPriceCents(), snapshot.ordinaryPriceCents(),
                snapshot.promotionVersion(), snapshot.acceptedAtMillis());
    }

    /** Marks the reservation released; false when it was already released. */
    boolean markReleased(String reservationId, long allocationId, long quantity);

    boolean isReleased(String reservationId);

    /** The reservation's current state, or empty when it was never materialised. */
    default Optional<SeckillOrderState> findState(String reservationId) {
        return Optional.empty();
    }

    /**
     * Atomically closes and releases one reservation once its captured
     * {@code created_at + timeout} deadline has passed. An already closed
     * reservation returns true without returning stock twice.
     */
    default boolean expireIfDue(String reservationId, Duration timeout) {
        return false;
    }

    /** Returns everything never held back to ordinary stock; the returned quantity. */
    long returnRemainder(long allocationId);

    /** One allocation row: what was allocated, what is held, what came back. */
    record Allocation(long allocationId, long skuId, long quantity, long held, long activityId) {
    }
}
