package com.frostloom.market.marketing;

/** One checkout's lock on a coupon. */
public record CouponReservation(long checkoutId, long couponInstanceId, String operationId) {
}
