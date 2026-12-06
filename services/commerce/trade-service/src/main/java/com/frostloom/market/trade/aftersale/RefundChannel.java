package com.frostloom.market.trade.aftersale;

/**
 * The payment channel's refund interface.
 *
 * <p>The reference is the channel's idempotency key, so a retry after an
 * ambiguous response returns the original refund rather than making a second.
 */
public interface RefundChannel {

    long refund(long requestId, long amountCents, String refundRef);
}
