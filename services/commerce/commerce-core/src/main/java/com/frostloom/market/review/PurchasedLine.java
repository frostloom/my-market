package com.frostloom.market.review;

/**
 * The purchase fact a review's entitlement is keyed by.
 *
 * <p>Trade is the authority for orders; this is the shape Review consumes, not
 * a copy of the order. {@code delivered} and {@code refundedUnits} are the two
 * facts the badge is computed from: a line is reviewable once delivered, and a
 * fully refunded line loses the badge.
 *
 * <p>{@code delivered} is a boolean, not the order's status string. The two
 * vocabularies do not agree — Trade marks a physical unit {@code SHIPPED} and a
 * fulfilment group {@code DELIVERED}, while the checkout carries
 * {@code PENDING_PAYMENT}/{@code PAID}/{@code CLOSED} — so an adapter that
 * passed the stored string through made a shipped order unreviewable while the
 * order page showed it as 已发货. The adapter decides "delivered" from the
 * fulfilment fact and hands this record a fact, not a word to re-interpret.
 */
public record PurchasedLine(
        long orderId,
        long lineId,
        String buyerSubjectId,
        long shopId,
        int quantity,
        int refundedUnits,
        boolean delivered,
        long merchantOrderId,
        int lineNo,
        long productId) {

    public PurchasedLine(long orderId, long lineId, String buyerSubjectId, long shopId,
            int quantity, int refundedUnits, boolean delivered) {
        this(orderId, lineId, buyerSubjectId, shopId, quantity, refundedUnits, delivered,
                0L, 0, 0L);
    }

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

    /** Every unit was refunded, so the purchase no longer stands. */
    public boolean fullyRefunded() {
        return refundedUnits >= quantity;
    }
}
