package com.frostloom.market.trade.checkout;

/**
 * A coupon the buyer named cannot be used for this checkout.
 *
 * <p>Raised for a coupon that is not the buyer's, is already locked or
 * redeemed, has expired, or whose template is stopped. None of these can be
 * fixed by retrying the same request, so the buyer is told rather than shown a
 * discount the confirm would refuse.
 */
public class CouponRejectedException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public CouponRejectedException(String message) {
        super(message);
    }
}
