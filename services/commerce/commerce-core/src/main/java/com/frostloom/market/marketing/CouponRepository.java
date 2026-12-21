package com.frostloom.market.marketing;

import java.util.Optional;

/** The coupon ledger. MySQL is the final authority; this is where it lives. */
public interface CouponRepository {

    Optional<Long> findByClaimKey(String subjectId, long templateId, String idemKey);

    int countForSubject(String subjectId, long templateId);

    long insert(String subjectId, long templateId, String idemKey);

    Optional<Instance> find(long instanceId);

    boolean lock(long instanceId, long checkoutId, String operationId);

    boolean redeem(long instanceId, long checkoutId);

    void release(long instanceId, long checkoutId, boolean expired);

    boolean compensationAllowed(long instanceId);

    boolean claimCompensation(long refundId, long instanceId);

    /** The recorded compensation's status, or empty when none was recorded. */
    default java.util.Optional<String> compensationStatus(long refundId, long instanceId) {
        return java.util.Optional.empty();
    }

    /** Records that the frozen rule did not allow a replacement for this refund. */
    default void markCompensationNotAllowed(long refundId, long instanceId) {
    }

    /** Records the replacement issued for this refund. */
    default void markCompensationIssued(long refundId, long instanceId, long replacementId) {
    }

    /** The replacement issued for an already-confirmed compensation, when one exists. */
    default java.util.Optional<Long> compensationReplacement(long refundId, long instanceId) {
        return java.util.Optional.empty();
    }

    long issueReplacement(String subjectId, long templateId, String idemKey);

    /** The template's per-subject claim limit. */
    int perSubjectLimit(long templateId);

    /**
     * The coupon's discount, from its template.
     *
     * <p>The amount belongs to the template, not to the instance: a coupon is
     * worth what it was issued under, even if the template's amount changes
     * later. Reading it from the joined template row is what keeps a quote the
     * ledger's own answer rather than the caller's.
     */
    long discountOf(long instanceId);

    /** Whether the coupon's validity has passed, by the database's clock. */
    boolean isExpired(long instanceId, java.time.Instant now);

    /** The coupons this checkout holds under this operation. */
    java.util.List<Long> lockedFor(long checkoutId, String operationId);

    /** One coupon instance. */
    record Instance(long instanceId, String subjectId, long templateId, String status,
            Long checkoutId) {
    }
}
