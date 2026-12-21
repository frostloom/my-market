package com.frostloom.market.marketing;

import java.time.Clock;
import java.time.Instant;
import java.util.List;
import java.util.Optional;

/**
 * Coupons: claim, lock, redeem, release, compensate.
 *
 * <p><b>Two authorities.</b> Redis admits a claim and nothing more; MySQL's
 * instance and ledger rows are the authority. A claim Redis admitted but MySQL
 * never wrote is not a coupon, and the retry carries the same claim key so the
 * second attempt converges instead of taking a second row.
 *
 * <p><b>Claim.</b> The claim key is checked before admission: a retried claim
 * returns the original instance and does not consume budget again. The per-subject
 * limit is checked against the ledger, not against Redis, because the ledger is
 * what the limit is about.
 *
 * <p><b>Lock.</b> A checkout's lock is idempotent on the operation id, so a
 * retried confirm does not lock twice; a coupon locked by another checkout is
 * refused; the buyer must own it; and an expired coupon cannot be locked.
 *
 * <p><b>Redeem and release.</b> Both are conditional on the lock still being the
 * caller's: a stale release for a checkout that has since been paid, or for a
 * lock that never existed, changes nothing. A lock released after its expiry
 * expires the coupon rather than making it available again.
 *
 * <p><b>Compensation.</b> A refund never revives a redeemed coupon; at most it
 * issues a replacement, and only when the frozen rule allows it. The refund id
 * is the deduplicator, so a redelivered refund event issues one replacement.
 */
public final class CouponLedgerService {

    /** Statuses that occupy a coupon; a lock cannot move past them. */
    private static final String AVAILABLE = "AVAILABLE";
    private static final String LOCKED = "LOCKED";
    private static final String REDEEMED = "REDEEMED";

    private final CouponRepository coupons;
    private final CouponAdmission admission;
    private final Clock clock;

    public CouponLedgerService(CouponRepository coupons, CouponAdmission admission) {
        this(coupons, admission, Clock.systemUTC());
    }

    public CouponLedgerService(CouponRepository coupons, CouponAdmission admission, Clock clock) {
        this.coupons = coupons;
        this.admission = admission;
        this.clock = clock;
    }

    /**
     * Claims one instance of a template for a subject.
     *
     * <p>The order matters: the claim key is checked first (a replay must not
     * consume budget), then the per-subject limit (the ledger's own rule), then
     * admission (Redis's stampede gate), then the insert.
     */
    public long claim(String subjectId, long templateId, String idemKey) {
        Optional<Long> replay = coupons.findByClaimKey(subjectId, templateId, idemKey);
        if (replay.isPresent()) {
            return replay.get();
        }
        int already = coupons.countForSubject(subjectId, templateId);
        if (already >= perSubjectLimit(templateId)) {
            throw new IllegalStateException(subjectId + " already holds " + already
                    + " of template " + templateId);
        }
        if (!admission.admit("coupon:" + templateId + ":" + subjectId)) {
            throw new IllegalStateException("template " + templateId + " is fully claimed");
        }
        // Redis admitted the claim; MySQL may still fail. The next attempt with
        // the same key re-checks and converges on the one row that exists.
        return coupons.insert(subjectId, templateId, idemKey);
    }

    /**
     * The template's per-subject limit.
     *
     * <p>Task 8's ledger has no template table yet; the limit is a property of
     * the template and the templates in this release are single-claim except
     * for the general one. The repository carries the value so a later template
     * table can supply it without changing this service's shape.
     */
    private int perSubjectLimit(long templateId) {
        return coupons.perSubjectLimit(templateId);
    }

    /**
     * What one coupon is worth to its owner, if it can still pay for an order.
     *
     * <p>Empty unless the coupon is the subject's, is AVAILABLE and has not
     * expired: a redeemed coupon is gone, a locked one belongs to another
     * order, and an expired one would show a discount confirm could not honour.
     * The amount is the template's, read here rather than computed by the
     * caller — a discount the caller invented would come off the total with
     * nothing on the other side.
     */
    public Optional<Long> quoteFor(String subjectId, long couponId) {
        if (subjectId == null || subjectId.isBlank()) {
            return Optional.empty();
        }
        Optional<CouponRepository.Instance> found = coupons.find(couponId);
        if (found.isEmpty()) {
            return Optional.empty();
        }
        CouponRepository.Instance instance = found.get();
        if (!instance.subjectId().equals(subjectId)) {
            return Optional.empty();
        }
        if (!AVAILABLE.equals(instance.status())) {
            return Optional.empty();
        }
        if (coupons.isExpired(couponId, clock.instant())) {
            return Optional.empty();
        }
        return Optional.of(coupons.discountOf(couponId));
    }

    /** Locks the coupons for a checkout, idempotent on the operation id. */
    public void reserveForCheckout(long checkoutId, List<Long> couponIds, String operationId) {
        reserveForCheckout(checkoutId, couponIds, operationId, null);
    }

    /** Locks the coupons for a checkout owned by {@code subjectId}, when known. */
    public void reserveForCheckout(long checkoutId, List<Long> couponIds, String operationId,
            String subjectId) {
        for (long couponId : couponIds) {
            CouponRepository.Instance instance = coupons.find(couponId)
                    .orElseThrow(() -> new IllegalStateException("no coupon " + couponId));
            if (subjectId != null && !instance.subjectId().equals(subjectId)) {
                throw new IllegalStateException("coupon " + couponId + " does not belong to "
                        + subjectId);
            }
            if (LOCKED.equals(instance.status()) && instance.checkoutId() != null
                    && instance.checkoutId() == checkoutId) {
                // A retried reserve for the same checkout: already locked.
                continue;
            }
            if (!AVAILABLE.equals(instance.status())) {
                throw new IllegalStateException("coupon " + couponId + " is " + instance.status());
            }
            if (coupons.isExpired(couponId, clock.instant())) {
                throw new IllegalStateException("coupon " + couponId + " has expired");
            }
            if (!coupons.lock(couponId, checkoutId, operationId)) {
                throw new IllegalStateException("coupon " + couponId + " was locked concurrently");
            }
        }
    }

    /** Redeems a checkout's locks; idempotent, so a redelivered payment event is a no-op. */
    public void commitCheckout(long checkoutId, String operationId) {
        for (long couponId : coupons.lockedFor(checkoutId, operationId)) {
            coupons.redeem(couponId, checkoutId);
        }
    }

    /**
     * Releases a checkout's locks.
     *
     * <p>A lock whose window closed while it was held becomes EXPIRED, not
     * AVAILABLE: the coupon's validity is the database's clock, not the
     * message's.
     */
    public void releaseCheckout(long checkoutId, String operationId) {
        Instant now = clock.instant();
        for (long couponId : coupons.lockedFor(checkoutId, operationId)) {
            coupons.release(couponId, checkoutId, coupons.isExpired(couponId, now));
        }
    }

    /**
     * The compensation rule frozen at checkout confirm, read by Trade before it
     * records the order's snapshot.
     */
    public boolean compensationRuleFor(String subjectId, long couponId) {
        CouponRepository.Instance instance = coupons.find(couponId)
                .orElseThrow(() -> new IllegalStateException("no coupon " + couponId));
        if (!instance.subjectId().equals(subjectId)) {
            throw new IllegalStateException("coupon " + couponId + " does not belong to "
                    + subjectId);
        }
        return coupons.compensationAllowed(couponId);
    }

    /**
     * Issues a replacement coupon for a redeemed one, judged by the rule frozen
     * for that refund rather than the template's current setting.
     *
     * <p>The redeemed fact is never rewritten. The refund id is the
     * compensation's deduplicator, so a redelivered refund event is a no-op.
     * A disallowed refund records {@code NOT_ALLOWED} and issues nothing.
     *
     * @return the replacement coupon id, or empty when none was issued
     */
    public Optional<Long> compensateRefund(long refundId, String operationId,
            long couponInstanceId, boolean replacementAllowed) {
        CouponRepository.Instance instance = coupons.find(couponInstanceId)
                .orElseThrow(() -> new IllegalStateException("no coupon " + couponInstanceId));
        if (!REDEEMED.equals(instance.status())) {
            throw new IllegalStateException("coupon " + couponInstanceId
                    + " was never redeemed; there is no discount to return");
        }
        boolean claimed = coupons.claimCompensation(refundId, couponInstanceId);
        if (!claimed) {
            String status = coupons.compensationStatus(refundId, couponInstanceId).orElse("");
            if ("ISSUED".equals(status)) {
                // A retried refund/event after the replacement was issued:
                // report the same replacement so the caller can reconcile its
                // own pending intent instead of recording NOT_ALLOWED.
                return coupons.compensationReplacement(refundId, couponInstanceId);
            }
            if (!"PENDING".equals(status)) {
                return Optional.empty();
            }
        }
        if (!replacementAllowed) {
            coupons.markCompensationNotAllowed(refundId, couponInstanceId);
            return Optional.empty();
        }
        long replacementId = coupons.issueReplacement(instance.subjectId(), instance.templateId(),
                "compensation:" + refundId + ":" + couponInstanceId);
        coupons.markCompensationIssued(refundId, couponInstanceId, replacementId);
        return Optional.of(replacementId);
    }

    /**
     * Issues a replacement coupon for a redeemed one, using the template's
     * current rule. Trade passes its frozen rule snapshot to the overload above.
     */
    public void compensateRefund(long refundId, String operationId, long couponInstanceId) {
        compensateRefund(refundId, operationId, couponInstanceId,
                coupons.compensationAllowed(couponInstanceId));
    }
}
