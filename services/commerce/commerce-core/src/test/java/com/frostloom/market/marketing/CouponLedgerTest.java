package com.frostloom.market.marketing;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import org.junit.jupiter.api.Test;

/**
 * Coupons: claiming, the checkout lock, redemption and refund compensation.
 *
 * <p>Two authorities, with a strict division. Redis is only admission — it
 * stops the stampede before it reaches MySQL — and MySQL's instance and ledger
 * rows are the final authority. A claim that Redis admitted but MySQL never
 * wrote is not a coupon, and the retry carries the same claim key.
 *
 * <p>The lock is a checkout's claim on a coupon. It is idempotent on the
 * operation id, so a retried confirm does not lock twice; it is released when
 * the checkout fails, redeemed when it is paid, and never released by a stale
 * message for a lock that has since been redeemed.
 *
 * <p>Each test names the production change that would make it fail.
 */
class CouponLedgerTest {

    private static final long TEMPLATE = 31L;
    private static final long TEMPLATE_LIMIT_ONE = 32L;
    private static final String SUBJECT = "subject-1";
    private static final long CHECKOUT = 5001L;

    private final InMemoryCoupons coupons = new InMemoryCoupons();
    private final InMemoryAdmission admission = new InMemoryAdmission();
    private final CouponLedgerService service = new CouponLedgerService(coupons, admission);

    /**
     * Fails if the ledger cannot tell a buyer what one of their coupons is
     * worth. Checkout asks this before showing a discount; without it the
     * caller would have to compute the amount itself, from a template it does
     * not own.
     */
    @Test
    void aCouponQuotesItsTemplatesAmountForItsOwner() {
        long instanceId = service.claim(SUBJECT, TEMPLATE, "claim");

        assertEquals(Optional.of(coupons.discountOf(instanceId)),
                service.quoteFor(SUBJECT, instanceId));
    }

    /**
     * Fails if a coupon quotes for a subject that does not own it. The quote is
     * the first place a coupon id from a request body is checked, and a wrong
     * answer here is a discount taken from another buyer's coupon.
     */
    @Test
    void aCouponDoesNotQuoteForAnotherSubject() {
        long instanceId = service.claim(SUBJECT, TEMPLATE, "claim");

        assertEquals(Optional.empty(), service.quoteFor("someone-else", instanceId));
    }

    /**
     * Fails if a spent or locked coupon still quotes. A redeemed coupon is
     * gone and a lock belongs to another order; quoting either would show a
     * discount confirm could not honour.
     */
    @Test
    void aSpentOrLockedCouponDoesNotQuote() {
        long redeemed = service.claim(SUBJECT, TEMPLATE, "a");
        long locked = service.claim(SUBJECT, TEMPLATE, "b");
        service.reserveForCheckout(CHECKOUT, List.of(redeemed), "op", SUBJECT);
        service.commitCheckout(CHECKOUT, "op");
        service.reserveForCheckout(CHECKOUT + 1, List.of(locked), "op", SUBJECT);

        assertEquals(Optional.empty(), service.quoteFor(SUBJECT, redeemed), "redeemed");
        assertEquals(Optional.empty(), service.quoteFor(SUBJECT, locked), "locked by a checkout");
    }

    /**
     * Fails if an expired coupon still quotes. The status stays AVAILABLE until
     * something reads the clock, so a quote that only checked the status would
     * show a discount the lock would then refuse.
     */
    @Test
    void anExpiredCouponDoesNotQuote() {
        long instanceId = service.claim(SUBJECT, TEMPLATE, "claim");
        coupons.expire(instanceId);

        assertEquals(Optional.empty(), service.quoteFor(SUBJECT, instanceId));
    }

    /**
     * Fails if an unknown coupon id quotes. An id the ledger has no row for has
     * no amount, and treating it as zero would hide a client bug as a no-op
     * discount.
     */
    @Test
    void anUnknownCouponDoesNotQuote() {
        assertEquals(Optional.empty(), service.quoteFor(SUBJECT, 9_999_999L));
    }

    /**
     * The bound Review Focus case: one claim per subject when the template
     * limits it to one, and a second claim is refused.
     *
     * <p>The limit is what makes a welfare coupon a welfare coupon. Without it
     * one subject takes the whole budget, and the budget is what the admission
     * step was protecting.
     */
    @Test
    void claimRespectsPerSubjectLimit() {
        long instanceId = service.claim(SUBJECT, TEMPLATE_LIMIT_ONE, "first");

        assertTrue(instanceId > 0);
        assertEquals(1, coupons.instancesFor(SUBJECT, TEMPLATE_LIMIT_ONE).size());
        assertThrows(IllegalStateException.class,
                () -> service.claim(SUBJECT, TEMPLATE_LIMIT_ONE, "second"));
    }

    /**
     * Fails if admission's refusal is ignored. When Redis says the budget is
     * gone, the claim must not reach MySQL and take a row the budget does not
     * cover.
     */
    @Test
    void aRefusedAdmissionDoesNotReachTheDatabase() {
        admission.refuseNext = true;

        assertThrows(IllegalStateException.class, () -> service.claim(SUBJECT, TEMPLATE, "c1"));
        assertEquals(0, coupons.instancesFor(SUBJECT, TEMPLATE).size(),
                "a refused admission must not create an instance");
    }

    /**
     * Fails if a Redis success is treated as a claimed coupon. Redis admitted
     * the claim and MySQL failed; the next attempt with the same key must
     * converge on one instance, not two.
     */
    @Test
    void aClaimWhosePersistFailedConvergesOnTheSameKey() {
        coupons.failNextInsert = true;

        assertThrows(RuntimeException.class, () -> service.claim(SUBJECT, TEMPLATE, "same"));
        assertEquals(0, coupons.instancesFor(SUBJECT, TEMPLATE).size());

        long instanceId = service.claim(SUBJECT, TEMPLATE, "same");
        assertEquals(1, coupons.instancesFor(SUBJECT, TEMPLATE).size(),
                "the retry with the same key creates one instance, not two");
        assertEquals(instanceId, coupons.instancesFor(SUBJECT, TEMPLATE).get(0));
    }

    /**
     * Fails if a claim retried after a timeout creates a second instance. The
     * claim key is the deduplicator, and it is checked before admission so the
     * replay does not consume budget.
     */
    @Test
    void aReplayedClaimReturnsTheOriginalInstance() {
        long first = service.claim(SUBJECT, TEMPLATE, "same");
        long second = service.claim(SUBJECT, TEMPLATE, "same");

        assertEquals(first, second);
        assertEquals(1, coupons.instancesFor(SUBJECT, TEMPLATE).size());
    }

    /**
     * Fails if locking is not idempotent on the operation id. A retried confirm
     * must not lock a second coupon or move the lock to a new checkout.
     */
    @Test
    void lockingTheSameCheckoutTwiceLocksOnce() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");

        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");

        assertEquals("LOCKED", coupons.status(coupon));
        assertEquals(CHECKOUT, coupons.lockedCheckout(coupon));
        assertEquals(1, coupons.lockWrites(coupon), "the second reserve is a no-op");
    }

    /**
     * Fails if a coupon already locked by another checkout can be locked again.
     * Two checkouts cannot both apply one coupon; the second must be refused.
     */
    @Test
    void aCouponLockedByAnotherCheckoutCannotBeLockedAgain() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");

        assertThrows(IllegalStateException.class,
                () -> service.reserveForCheckout(6001L, List.of(coupon), "op-2"));
        assertEquals(CHECKOUT, coupons.lockedCheckout(coupon), "the original lock stands");
    }

    /**
     * Fails if a coupon the buyer does not own can be locked. The lock is a
     * claim on a buyer's coupon, not a general discount code.
     */
    @Test
    void aCouponOfAnotherSubjectCannotBeLocked() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");

        assertThrows(IllegalStateException.class,
                () -> service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1", "subject-2"));
        assertEquals("AVAILABLE", coupons.status(coupon));
    }

    /**
     * Fails if an expired coupon can be locked. The expiry check is by the
     * database's clock, not the caller's.
     */
    @Test
    void anExpiredCouponCannotBeLocked() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        coupons.expire(coupon);

        assertThrows(IllegalStateException.class,
                () -> service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1"));
        assertEquals("AVAILABLE", coupons.status(coupon),
                "a refused lock leaves the instance untouched; the expiry sweep owns the status");
    }

    /**
     * Fails if a paid checkout's coupons can be released. A release for a
     * checkout that has since been paid must not undo the redemption.
     */
    @Test
    void aRedeemedCouponCannotBeReleased() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");
        service.commitCheckout(CHECKOUT, "op-1");

        service.releaseCheckout(CHECKOUT, "op-1");

        assertEquals("REDEEMED", coupons.status(coupon), "a redeemed coupon is terminal");
    }

    /**
     * Fails if release is not idempotent. A retried release for a checkout that
     * never locked must not touch another checkout's lock.
     */
    @Test
    void aReleaseForACheckoutThatNeverLockedDoesNothing() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(6001L, List.of(coupon), "op-other");

        service.releaseCheckout(CHECKOUT, "op-never");

        assertEquals("LOCKED", coupons.status(coupon), "the other checkout's lock stands");
        assertEquals(6001L, coupons.lockedCheckout(coupon));
    }

    /**
     * Fails if commit is not idempotent on the operation id. A redelivered
     * payment event must redeem once and then be a no-op.
     */
    @Test
    void committingTwiceRedeemsOnce() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");

        service.commitCheckout(CHECKOUT, "op-1");
        service.commitCheckout(CHECKOUT, "op-1");

        assertEquals("REDEEMED", coupons.status(coupon));
        assertEquals(1, coupons.redeemWrites(coupon), "the second commit is a no-op");
    }

    /**
     * Fails if a commit for a checkout that never locked redeems anything. The
     * checkout id must match the lock.
     */
    @Test
    void aCommitForAnUnlockedCheckoutRedeemsNothing() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(6001L, List.of(coupon), "op-other");

        service.commitCheckout(CHECKOUT, "op-1");

        assertEquals("LOCKED", coupons.status(coupon));
    }

    /**
     * Fails if release moves a coupon to AVAILABLE after its expiry has passed.
     * A coupon whose window closed while it was locked is expired, not usable.
     */
    @Test
    void aReleaseAfterExpiryExpiresTheCoupon() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");
        coupons.passExpiry(coupon);

        service.releaseCheckout(CHECKOUT, "op-1");

        assertEquals("EXPIRED", coupons.status(coupon), "a lock released after expiry expires");
    }

    /**
     * Fails if a refund re-enables the redeemed coupon. Redemption is terminal;
     * a refund issues a new coupon at most, and the original stays redeemed.
     */
    @Test
    void aRefundCompensationNeverRevivesTheRedeemedCoupon() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");
        service.commitCheckout(CHECKOUT, "op-1");

        service.compensateRefund(9001L, "refund-op", coupon);

        assertEquals("REDEEMED", coupons.status(coupon), "the redeemed fact is not rewritten");
    }

    /**
     * Fails if a full refund issues no replacement when the frozen rule allows
     * one. The buyer paid for the goods and lost the coupon; a full refund
     * returns both.
     */
    @Test
    void aFullRefundIssuesOneReplacementCoupon() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");
        service.commitCheckout(CHECKOUT, "op-1");
        coupons.frozenRuleAllowsCompensation(coupon);

        service.compensateRefund(9001L, "refund-op", coupon);

        assertEquals(2, coupons.instancesFor(SUBJECT, TEMPLATE).size(),
                "the original plus one replacement");
        assertEquals(1, coupons.compensationsFor(9001L), "one compensation per refund");
    }

    /**
     * Fails if a partial refund defaults to replacing the whole coupon. The
     * frozen rule decides; a partial refund that does not qualify replaces
     * nothing.
     */
    @Test
    void aPartialRefundDoesNotDefaultToAWholeCoupon() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");
        service.commitCheckout(CHECKOUT, "op-1");

        service.compensateRefund(9001L, "refund-op", coupon);

        assertEquals(1, coupons.instancesFor(SUBJECT, TEMPLATE).size(),
                "a rule that does not allow compensation replaces nothing");
    }

    /**
     * Fails if a redelivered refund event issues a second replacement. The
     * refund id is the compensation's deduplicator.
     */
    @Test
    void aReplayedRefundEventIssuesOneReplacement() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");
        service.commitCheckout(CHECKOUT, "op-1");
        coupons.frozenRuleAllowsCompensation(coupon);

        service.compensateRefund(9001L, "refund-op", coupon);
        service.compensateRefund(9001L, "refund-op", coupon);

        assertEquals(2, coupons.instancesFor(SUBJECT, TEMPLATE).size(),
                "the original plus exactly one replacement");
        assertEquals(1, coupons.compensationsFor(9001L));
    }

    /**
     * Fails if a compensation can be issued for a coupon that was never
     * redeemed. There is no discount to return if nothing was used.
     */
    @Test
    void aCompensationForAnUnredeemedCouponIsRefused() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");

        assertThrows(IllegalStateException.class,
                () -> service.compensateRefund(9001L, "refund-op", coupon));
    }

    /**
     * Fails if compensation reads the template's live rule instead of the rule
     * frozen for the refund. A later template edit must not change what an
     * already-paid order is owed.
     */
    @Test
    void anExplicitFrozenRuleAllowsCompensationEvenWhenTheTemplateDoesNot() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");
        service.commitCheckout(CHECKOUT, "op-1");

        service.compensateRefund(9001L, "refund-op", coupon, true);

        assertEquals(2, coupons.instancesFor(SUBJECT, TEMPLATE).size(),
                "the frozen rule allows one replacement");
    }

    /**
     * Fails if an explicit frozen rule that disallows compensation still issues
     * a replacement because the template currently allows it.
     */
    @Test
    void aFrozenRuleThatDisallowsReplacesNothingEvenWhenTheTemplateAllows() {
        long coupon = service.claim(SUBJECT, TEMPLATE, "c1");
        service.reserveForCheckout(CHECKOUT, List.of(coupon), "op-1");
        service.commitCheckout(CHECKOUT, "op-1");
        coupons.frozenRuleAllowsCompensation(coupon);

        service.compensateRefund(9001L, "refund-op", coupon, false);

        assertEquals(1, coupons.instancesFor(SUBJECT, TEMPLATE).size(),
                "a frozen rule that disallows compensation replaces nothing");
    }

    // ---- fakes ----

    /** Redis's role: admission only. It can refuse, and it counts what it admitted. */
    static final class InMemoryAdmission implements CouponAdmission {
        private final Map<String, Integer> admitted = new HashMap<>();
        boolean refuseNext;

        @Override
        public boolean admit(String key) {
            if (refuseNext) {
                refuseNext = false;
                return false;
            }
            admitted.merge(key, 1, Integer::sum);
            return true;
        }

        int admittedCount(String key) {
            return admitted.getOrDefault(key, 0);
        }
    }

    /** MySQL's role: the authority. */
    static final class InMemoryCoupons implements CouponRepository {
        private final Map<Long, CouponInstance> instances = new HashMap<>();
        private final Map<String, Long> byClaimKey = new HashMap<>();
        private final Map<Long, Integer> lockWrites = new HashMap<>();
        private final Map<Long, Integer> redeemWrites = new HashMap<>();
        private final Set<Long> compensationAllowed = new HashSet<>();
        private final Map<Long, Integer> compensations = new HashMap<>();
        private final Set<String> compensatedRefunds = new HashSet<>();
        private long next = 1;
        boolean failNextInsert;

        @Override
        public Optional<Long> findByClaimKey(String subjectId, long templateId, String idemKey) {
            return Optional.ofNullable(byClaimKey.get(subjectId + "|" + templateId + "|" + idemKey));
        }

        @Override
        public int countForSubject(String subjectId, long templateId) {
            return (int) instances.values().stream()
                    .filter(i -> i.subjectId().equals(subjectId) && i.templateId() == templateId)
                    .count();
        }

        @Override
        public long insert(String subjectId, long templateId, String idemKey) {
            if (failNextInsert) {
                failNextInsert = false;
                throw new IllegalStateException("the database is unavailable");
            }
            long id = next++;
            instances.put(id, new CouponInstance(id, subjectId, templateId, "AVAILABLE", null));
            byClaimKey.put(subjectId + "|" + templateId + "|" + idemKey, id);
            return id;
        }

        @Override
        public Optional<CouponRepository.Instance> find(long instanceId) {
            return Optional.ofNullable(instances.get(instanceId))
                    .map(i -> new CouponRepository.Instance(i.instanceId(), i.subjectId(),
                            i.templateId(), i.status(), i.checkoutId()));
        }

        @Override
        public boolean lock(long instanceId, long checkoutId, String operationId) {
            CouponInstance instance = instances.get(instanceId);
            if (!"AVAILABLE".equals(instance.status())) {
                return false;
            }
            instances.put(instanceId, instance.withStatus("LOCKED", checkoutId));
            lockWrites.merge(instanceId, 1, Integer::sum);
            return true;
        }

        @Override
        public boolean redeem(long instanceId, long checkoutId) {
            CouponInstance instance = instances.get(instanceId);
            if (!"LOCKED".equals(instance.status()) || instance.checkoutId() != checkoutId) {
                return false;
            }
            instances.put(instanceId, instance.withStatus("REDEEMED", checkoutId));
            redeemWrites.merge(instanceId, 1, Integer::sum);
            return true;
        }

        @Override
        public void release(long instanceId, long checkoutId, boolean expired) {
            CouponInstance instance = instances.get(instanceId);
            if (!"LOCKED".equals(instance.status()) || instance.checkoutId() != checkoutId) {
                return;
            }
            instances.put(instanceId, instance.withStatus(expired ? "EXPIRED" : "AVAILABLE", null));
        }

        @Override
        public boolean compensationAllowed(long instanceId) {
            return compensationAllowed.contains(instanceId);
        }

        @Override
        public boolean claimCompensation(long refundId, long instanceId) {
            return compensatedRefunds.add(refundId + "|" + instanceId);
        }

        @Override
        public long issueReplacement(String subjectId, long templateId, String idemKey) {
            String key = idemKey.substring("compensation:".length());
            int colon = key.indexOf(':');
            long refundId = Long.parseLong(colon < 0 ? key : key.substring(0, colon));
            compensations.merge(refundId, 1, Integer::sum);
            return insert(subjectId, templateId, idemKey);
        }

        @Override
        public int perSubjectLimit(long templateId) {
            return templateId == TEMPLATE_LIMIT_ONE ? 1 : 10;
        }

        @Override
        public long discountOf(long instanceId) {
            return instances.get(instanceId).discountCents();
        }

        @Override
        public boolean isExpired(long instanceId, java.time.Instant now) {
            return instances.get(instanceId).expired();
        }

        @Override
        public List<Long> lockedFor(long checkoutId, String operationId) {
            List<Long> ids = new ArrayList<>();
            instances.values().stream()
                    .filter(i -> "LOCKED".equals(i.status()) && i.checkoutId() != null
                            && i.checkoutId() == checkoutId)
                    .forEach(i -> ids.add(i.instanceId()));
            return ids;
        }

        List<Long> instancesFor(String subjectId, long templateId) {
            List<Long> ids = new ArrayList<>();
            instances.values().stream()
                    .filter(i -> i.subjectId().equals(subjectId) && i.templateId() == templateId)
                    .forEach(i -> ids.add(i.instanceId()));
            ids.sort(Long::compare);
            return ids;
        }

        String status(long instanceId) {
            return instances.get(instanceId).status();
        }

        Long lockedCheckout(long instanceId) {
            return instances.get(instanceId).checkoutId();
        }

        int lockWrites(long instanceId) {
            return lockWrites.getOrDefault(instanceId, 0);
        }

        int redeemWrites(long instanceId) {
            return redeemWrites.getOrDefault(instanceId, 0);
        }

        /**
         * Expires the coupon the way the real ledger does: the validity date
         * passes, the status stays AVAILABLE until something reads the clock.
         * Flipping the status here would hide whether the service checks the
         * date or only the status.
         */
        void expire(long instanceId) {
            instances.put(instanceId, instances.get(instanceId).withExpiredNow());
        }

        void passExpiry(long instanceId) {
            // The lock is still held; only the clock has moved. The release
            // must read the clock and expire rather than make it available.
            instances.put(instanceId, instances.get(instanceId).withExpiredNow());
        }

        void frozenRuleAllowsCompensation(long instanceId) {
            compensationAllowed.add(instanceId);
        }

        int compensationsFor(long refundId) {
            return compensations.getOrDefault(refundId, 0);
        }
    }

    /** One coupon instance. */
    record CouponInstance(long instanceId, String subjectId, long templateId, String status,
            Long checkoutId, boolean expired, long discountCents) {

        CouponInstance(long instanceId, String subjectId, long templateId, String status, Long checkoutId) {
            this(instanceId, subjectId, templateId, status, checkoutId, false, 500L);
        }

        CouponInstance withStatus(String newStatus, Long newCheckoutId) {
            return new CouponInstance(instanceId, subjectId, templateId, newStatus, newCheckoutId,
                    expired, discountCents);
        }

        CouponInstance withExpiredNow() {
            return new CouponInstance(instanceId, subjectId, templateId, status, checkoutId, true,
                    discountCents);
        }
    }
}
