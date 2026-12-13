package com.frostloom.market.trade.seckill;

import java.util.Optional;

/**
 * Consumes Go's seckill commands and creates the authoritative Trade order.
 *
 * <p>This is the only place a seckill becomes an order. Go's Kafka
 * "accepted" fact is for analysis and drives nothing here; the RocketMQ
 * command does, and it is at-least-once.
 *
 * <p>Order of decisions: the reservation is looked up first, so a redelivery
 * returns the original order without touching stock; then the frozen window,
 * because a command accepted before the window closed is still valid while one
 * that arrives after is refused; then the allocation's remaining quantity,
 * because Go may only sell what Trade allocated.
 *
 * <p>A release returns the unit to the allocation it came from, never to
 * ordinary stock: during the campaign that stock is the campaign's to sell
 * again. Only the end of the campaign returns what was never sold to the
 * ordinary bucket, and it does so through the allocation's own returned
 * counter so the two ledgers still reconcile.
 */
public final class SeckillOrderConsumer {

    private final SeckillOrderRepository orders;

    public SeckillOrderConsumer(SeckillOrderRepository orders) {
        this.orders = orders;
    }

    /**
     * Creates one order for a reservation, or returns the one that already
     * exists for it.
     */
    public long createOrder(SeckillReservationCommand command) {
        SeckillReservationSnapshot snapshot = command.snapshot();
        SeckillOrderRepository.Allocation allocation = orders.findAllocation(command.allocationId())
                .orElseThrow(() -> new SeckillConflictException(
                        "allocation " + command.allocationId() + " was never issued by Trade"));
        if (allocation.activityId() != snapshot.activityId()
                || allocation.skuId() != snapshot.skuId()) {
            throw new SeckillConflictException("allocation " + command.allocationId()
                    + " does not belong to activity " + snapshot.activityId()
                    + " and sku " + snapshot.skuId());
        }
        Optional<Long> existing = orders.findOrder(command.reservationId());
        if (existing.isPresent()) {
            // The transport is at-least-once: the redelivery is the same order,
            // and no stock moves a second time.
            return existing.get();
        }
        if (snapshot.acceptedAfterWindowClose()) {
            throw new SeckillConflictException("reservation " + command.reservationId()
                    + " was accepted after its campaign window closed");
        }
        // Reserving and inserting are one repository call because they must be
        // one transaction: two concurrent deliveries of one reservation both
        // pass the lookup above, and a reserve outside the insert's
        // transaction leaks a held unit when the loser's insert is a
        // duplicate. The store rolls the loser's reserve back with its insert.
        return orders.reserveAndInsert(command.reservationId(), command.tenantId(),
                command.allocationId(), snapshot);
    }

    /**
     * Releases a reservation's unit back to the allocation it came from.
     *
     * <p>A release for a reservation that never created an order is a no-op:
     * there is no stock to give back, and crediting one would invent stock.
     * A second release of the same reservation is also a no-op — the store's
     * conditional flip of the released flag is the deduplicator, so there is
     * no second check here to drift from it.
     */
    public void release(String reservationId, String reason) {
        Optional<Long> order = orders.findOrder(reservationId);
        if (order.isEmpty()) {
            return;
        }
        SeckillOrderRepository.Allocation allocation = allocationFor(reservationId);
        long quantity = quantityFor(reservationId);
        if ("CAMPAIGN_ENDED".equals(reason)) {
            closeCampaign(allocation.allocationId(), allocation.activityId());
        } else if (!"ACTIVE_CAMPAIGN".equals(reason)) {
            throw new IllegalArgumentException("unknown seckill release reason: " + reason);
        }
        orders.markReleased(reservationId, allocation.allocationId(), quantity);
    }

    /**
     * Ends a campaign: whatever the allocation never sold becomes ordinary
     * stock.
     *
     * <p>Returns the quantity that went back. A campaign whose allocation no
     * longer exists is refused rather than silently skipped, because the caller
     * asked to close a specific allocation.
     */
    public long closeCampaign(long allocationId, long activityId) {
        SeckillOrderRepository.Allocation allocation = orders.findAllocation(allocationId)
                .orElseThrow(() -> new IllegalStateException(
                        "allocation " + allocationId + " was never issued by Trade"));
        if (allocation.activityId() != activityId) {
            throw new SeckillConflictException("allocation " + allocationId
                    + " does not belong to activity " + activityId);
        }
        return orders.returnRemainder(allocationId);
    }

    private SeckillOrderRepository.Allocation allocationFor(String reservationId) {
        long allocationId = orders.allocationOf(reservationId)
                .orElseThrow(() -> new IllegalStateException(
                        "no allocation recorded for reservation " + reservationId));
        return orders.findAllocation(allocationId)
                .orElseThrow(() -> new IllegalStateException(
                        "allocation " + allocationId + " was never issued by Trade"));
    }

    private long quantityFor(String reservationId) {
        return orders.quantityOf(reservationId);
    }
}
