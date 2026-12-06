package com.frostloom.market.review;

/**
 * The purchase fact a review's entitlement is keyed by.
 *
 * <p>Trade is the authority for orders; this is the shape Review consumes, not
 * a copy of the order. {@code delivered} and {@code refundedUnits} are the two
 * facts the badge is computed from: a line is reviewable once delivered, and a
 * fully refunded line loses the badge.
 */
public record PurchasedLine(
        long orderId,
        long lineId,
        String buyerSubjectId,
        long shopId,
        int quantity,
        int refundedUnits,
        String status) {

    public PurchasedLine {
        if (orderId <= 0 || lineId <= 0) {
            throw new IllegalArgumentException("order and line ids must be positive");
        }
        if (buyerSubjectId == null || buyerSubjectId.isBlank()) {
            throw new IllegalArgumentException("buyerSubjectId must not be blank");
        }
        if (shopId <= 0) {
            throw new IllegalArgumentException("shopId must be positive");
        }
        if (quantity <= 0) {
            throw new IllegalArgumentException("quantity must be positive");
        }
    }

    /** The line was delivered to the buyer and may be reviewed. */
    public boolean delivered() {
        return "FULFILLED".equals(status) || "DELIVERED".equals(status);
    }

    /** Every unit was refunded, so the purchase no longer stands. */
    public boolean fullyRefunded() {
        return refundedUnits >= quantity;
    }
}
