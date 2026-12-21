package com.frostloom.market.trade.checkout;

import com.frostloom.market.marketing.CouponLedgerService;
import java.util.List;

/**
 * The coupon ledger, reached through Commerce Core's own service.
 *
 * <p>Trade holds no write grant on the coupon tables, so this adapter does not
 * write them itself: it delegates to {@link CouponLedgerService}, the ledger's
 * authority, and translates that service's refusals into the port's typed one.
 * The service enforces ownership, availability, expiry and idempotency; this
 * class adds no rule of its own beyond refusing a request it cannot honour.
 *
 * <p>Every call carries the buyer's subject and the checkout it pays for. A
 * coupon id from a request body is never trusted to name its own owner — the
 * ledger checks that against the row.
 */
public final class LedgerCouponPort implements CouponPort {

    private final CouponLedgerService ledger;

    public LedgerCouponPort(CouponLedgerService ledger) {
        this.ledger = ledger;
    }

    /**
     * What the named coupons are worth to this buyer.
     *
     * <p>Summed from the ledger's own template amounts, one coupon at a time so
     * a refusal names the coupon that caused it. A coupon that is not the
     * buyer's, is not available or has expired is refused before it can reach
     * the total.
     */
    @Override
    public long quote(String subjectId, List<Long> couponIds) {
        long total = 0;
        for (long couponId : couponIds) {
            total += ledger.quoteFor(subjectId, couponId)
                    .orElseThrow(() -> new CouponRejectedException(
                            "coupon " + couponId + " is not usable by " + subjectId));
        }
        return total;
    }

    @Override
    public void reserve(String subjectId, long checkoutId, List<Long> couponIds,
            String operationId) {
        try {
            ledger.reserveForCheckout(checkoutId, couponIds, operationId, subjectId);
        } catch (RuntimeException refusal) {
            throw new CouponRejectedException(refusal.getMessage());
        }
    }

    @Override
    public void commit(long checkoutId, String operationId) {
        ledger.commitCheckout(checkoutId, operationId);
    }

    @Override
    public void release(long checkoutId, String operationId) {
        ledger.releaseCheckout(checkoutId, operationId);
    }

    @Override
    public List<CompensationRule> compensationRules(String subjectId, List<Long> couponIds) {
        java.util.ArrayList<CompensationRule> rules = new java.util.ArrayList<>();
        for (long couponId : couponIds) {
            try {
                rules.add(new CompensationRule(couponId,
                        ledger.compensationRuleFor(subjectId, couponId)));
            } catch (RuntimeException refusal) {
                throw new CouponRejectedException(refusal.getMessage());
            }
        }
        return rules;
    }

    @Override
    public long compensateRefund(long refundId, String operationId, long couponId,
            boolean replacementAllowed) {
        return ledger.compensateRefund(refundId, operationId, couponId, replacementAllowed)
                .orElse(0L);
    }
}
