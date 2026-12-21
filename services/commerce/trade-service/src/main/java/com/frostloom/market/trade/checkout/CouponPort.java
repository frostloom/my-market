package com.frostloom.market.trade.checkout;

import java.util.List;

/**
 * The coupon ledger, as checkout sees it.
 *
 * <p>The ledger is Commerce Core's authority and Trade holds no write grant on
 * it, so Trade never computes a discount from a coupon id. It asks the ledger
 * what the coupons are worth, and asks it to lock them for the order. A
 * discount Trade invented would take money off the total with nothing on the
 * other side.
 *
 * <p>Every call is keyed by the buyer's subject and the order the coupons pay
 * for. The ledger checks ownership itself, so a coupon id from a request body
 * cannot spend another buyer's coupon.
 */
public interface CouponPort {

    /**
     * What the named coupons are worth to this buyer.
     *
     * <p>Throws {@link CouponRejectedException} for a coupon that is not the
     * buyer's, is not available, or has expired. The preview refuses rather than
     * showing a discount that confirm would then be unable to honour.
     */
    long quote(String subjectId, List<Long> couponIds);

    /**
     * Locks the coupons for one order, idempotent on the operation id.
     *
     * <p>Called inside confirm, after the order id is known, so the lock names
     * the order it pays for: a confirm that fails to write can then release
     * exactly those coupons, and a retried confirm locks once.
     */
    void reserve(String subjectId, long checkoutId, List<Long> couponIds, String operationId);

    /** Redeems the coupons locked for this checkout; idempotent. */
    void commit(long checkoutId, String operationId);

    /** Gives back the coupons locked for this checkout under this command. */
    void release(long checkoutId, String operationId);

    /** One lock, as the port records it. */
    record Lock(String subjectId, long checkoutId, String operationId, long couponId) {
    }

    /** The compensation rule frozen with the checkout for one coupon. */
    record CompensationRule(long couponId, boolean fullRefundReplacement) {
    }

    /**
     * Reads each coupon's compensation rule at confirm, so the order can freeze
     * what the ledger allows now. A port with no rule source refuses to promise
     * compensation.
     */
    default List<CompensationRule> compensationRules(String subjectId, List<Long> couponIds) {
        return couponIds.stream().map(id -> new CompensationRule(id, false)).toList();
    }

    /**
     * Asks the ledger to compensate one redeemed coupon after a successful
     * refund, judged by the frozen rule and refund qualification.
     *
     * @return the replacement coupon id, or 0 when the rule issues none
     */
    default long compensateRefund(long refundId, String operationId, long couponId,
            boolean replacementAllowed) {
        return 0L;
    }

    /**
     * A ledger that accepts no coupons.
     *
     * <p>Used by a deployment with no coupon authority wired: a coupon id in the
     * request is refused rather than silently ignored, because a buyer who named
     * a coupon and was charged full price has been misled.
     */
    static CouponPort none() {
        return new CouponPort() {
            @Override
            public long quote(String subjectId, List<Long> couponIds) {
                throw new CouponRejectedException("this deployment accepts no coupons");
            }

            @Override
            public void reserve(String subjectId, long checkoutId, List<Long> couponIds,
                    String operationId) {
                throw new CouponRejectedException("this deployment accepts no coupons");
            }

            @Override
            public void commit(long checkoutId, String operationId) {
            }

            @Override
            public void release(long checkoutId, String operationId) {
            }
        };
    }
}
