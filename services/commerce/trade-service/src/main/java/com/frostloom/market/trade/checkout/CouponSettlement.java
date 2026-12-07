package com.frostloom.market.trade.checkout;

/**
 * The coupon commands a checkout's terminal state drives.
 *
 * <p>Checkout locks coupons when it writes the order and nothing else: the
 * lock is only half the lifecycle. A settled order redeems what it locked, and
 * an order that closes unpaid gives it back. Both are keyed by the buyer's
 * confirm command, which the ledger uses as the operation id — so a payment
 * callback and the deadline sweep can both fire and the second call is a no-op.
 *
 * <p>The checkout's idem key is that command. It is stored on the checkout row
 * and passed here, never re-derived: a release under a different operation id
 * would match no lock and leave the coupon locked for good.
 */
public final class CouponSettlement {

    private final CouponPort coupons;

    public CouponSettlement(CouponPort coupons) {
        this.coupons = coupons;
    }

    /** The order was paid: its coupons are spent. */
    public void onPaid(long checkoutId, String operationId) {
        coupons.commit(checkoutId, operationId);
    }

    /** The order closed unpaid: its coupons go back to the buyer. */
    public void onClosed(long checkoutId, String operationId) {
        coupons.release(checkoutId, operationId);
    }
}
