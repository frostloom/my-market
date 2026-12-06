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

    long issueReplacement(String subjectId, long templateId, String idemKey);

    /** The template's per-subject claim limit. */
    int perSubjectLimit(long templateId);

    /** Whether the coupon's validity has passed, by the database's clock. */
    boolean isExpired(long instanceId, java.time.Instant now);

    /** The coupons this checkout holds under this operation. */
    java.util.List<Long> lockedFor(long checkoutId, String operationId);

    /** One coupon instance. */
    record Instance(long instanceId, String subjectId, long templateId, String status,
            Long checkoutId) {
    }
}
