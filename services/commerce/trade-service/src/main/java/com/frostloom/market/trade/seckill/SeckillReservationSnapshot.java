package com.frostloom.market.trade.seckill;

/**
 * What Go froze when it accepted a seckill reservation.
 *
 * <p>Prices, the campaign window and the promotion version are the accepted
 * facts. Trade builds the order from these, so a later edit to the campaign
 * cannot change what a buyer already accepted, and a late command is judged by
 * this window rather than by the broker's delivery time.
 */
public record SeckillReservationSnapshot(
        long activityId,
        long skuId,
        long seckillPriceCents,
        long ordinaryPriceCents,
        long quantity,
        long startAtMillis,
        long endAtMillis,
        long acceptedAtMillis,
        long promotionVersion) {

    public SeckillReservationSnapshot {
        if (activityId <= 0 || skuId <= 0) {
            throw new IllegalArgumentException("activity and sku ids must be positive");
        }
        if (quantity <= 0) {
            throw new IllegalArgumentException("quantity must be positive");
        }
        if (seckillPriceCents < 0 || ordinaryPriceCents < 0) {
            throw new IllegalArgumentException("prices must not be negative");
        }
        if (endAtMillis <= startAtMillis) {
            throw new IllegalArgumentException("the campaign window must be non-empty");
        }
    }

    /**
     * Whether Go accepted the reservation after its campaign window had closed.
     *
     * <p>The acceptance time is the frozen fact, not the broker's delivery
     * time: a message queued before the window closed is valid however late it
     * is consumed.
     */
    public boolean acceptedAfterWindowClose() {
        return acceptedAtMillis >= endAtMillis;
    }
}
