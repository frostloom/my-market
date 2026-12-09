package com.frostloom.market.trade.fulfillment;

/**
 * The merchant's hand-over, as the controller calls it.
 *
 * <p>An interface so the controller can be tested against a fake that records
 * the command, while production runs the JDBC service. The contract is the
 * command's shape: a shop, an order line, a waybill and the version the screen
 * read.
 */
public interface MerchantShipping {

    /** What the merchant sees after a successful hand-over. */
    record Shipped(long taskId, long orderId, long lineId, String trackingRef, String state) {
    }

    Shipped ship(String subjectId, long shopId, long orderId, long lineId, String trackingRef,
            long expectedVersion);
}
