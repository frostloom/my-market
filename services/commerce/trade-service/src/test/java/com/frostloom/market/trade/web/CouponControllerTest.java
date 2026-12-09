package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.marketing.CouponAdmission;
import com.frostloom.market.marketing.CouponLedgerService;
import com.frostloom.market.marketing.CouponRepository;
import com.frostloom.market.marketing.CouponWelfare;
import com.frostloom.market.security.PrincipalContext;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The buyer's coupon endpoints.
 *
 * <p>Two questions and one command: what may I claim, what do I hold, and claim
 * that one. The buyer is the verified principal in all three — the request
 * types accept {@code subjectId} only so a client that sends one is not
 * rejected for an unknown property, and it is never read.
 *
 * <p>The claim is the only write, and it is the one place a coupon id from a
 * request body reaches the ledger. The ledger checks ownership, the limit and
 * the budget itself; the controller's job is to refuse a request it cannot
 * honour with a status the page can explain, rather than a 500.
 *
 * <p>Each test names the production change that would make it fail.
 */
class CouponControllerTest {

    private static final Clock CLOCK =
            Clock.fixed(Instant.parse("2026-06-01T00:00:00Z"), ZoneOffset.UTC);
    private static final String SUBJECT = "subject-1";
    private static final long TEMPLATE = 31L;
    private static final long LIMIT_ONE = 32L;

    private final InMemoryCoupons coupons = new InMemoryCoupons();
    private final CouponLedgerService ledger = new CouponLedgerService(coupons, admitAll());
    private final FakeWelfare welfare = new FakeWelfare(coupons);
    private final CouponController controller = new CouponController(welfare, ledger, CLOCK);

    private static PrincipalContext buyer(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private static CouponAdmission admitAll() {
        return key -> true;
    }

    /**
     * Fails if the list is built for a subject from the body. The coupons are
     * the buyer's; a body field would let one account read another's welfare.
     */
    @Test
    void theListIsScopedToTheVerifiedBuyer() {
        welfare.owned(SUBJECT, new CouponWelfare.Owned(7L, TEMPLATE, "满 100 减 10", "AVAILABLE", 1000L));
        welfare.owned("subject-2", new CouponWelfare.Owned(8L, TEMPLATE, "满 100 减 10", "AVAILABLE", 1000L));

        CouponController.WelfareView view = controller.list(buyer(SUBJECT)).getBody();

        assertEquals(List.of(7L), view.coupons().stream().map(CouponController.CouponView::couponId)
                .toList());
    }

    /**
     * Fails if the offers are omitted. A page that only listed held coupons
     * would give the buyer no way to acquire one.
     */
    @Test
    void theListCarriesTheOffersToo() {
        welfare.offer(new CouponWelfare.Offer(TEMPLATE, "满 100 减 10", 1000L, false, true));

        CouponController.WelfareView view = controller.list(buyer(SUBJECT)).getBody();

        assertEquals(1, view.offers().size());
        assertEquals(TEMPLATE, view.offers().get(0).templateId());
        assertEquals(true, view.offers().get(0).claimable());
    }

    /**
     * Fails if the read is taken at some other instant than the caller's. The
     * page's "expired" and the ledger's must agree, and the clock is the only
     * thing that makes them.
     */
    @Test
    void theReadUsesTheControllersClock() {
        controller.list(buyer(SUBJECT));

        assertEquals(CLOCK.instant(), welfare.lastRead);
    }

    /**
     * Fails if a claim lands on the body's subject. The claim is the one write
     * here; taking the subject from the request would let one account claim
     * into another's welfare.
     */
    @Test
    void aClaimLandsOnTheVerifiedBuyer() {
        welfare.offer(new CouponWelfare.Offer(TEMPLATE, "满 100 减 10", 1000L, false, true));

        controller.claim(buyer(SUBJECT), TEMPLATE,
                new CouponController.ClaimRequest("op-1", "subject-2"));

        assertEquals(List.of(SUBJECT), coupons.claimSubjects);
    }

    /**
     * Fails if the claim is not idempotent on the client's operation id. A
     * retried click carries the same key and must return the coupon it already
     * claimed, not take a second one.
     */
    @Test
    void aRetriedClaimReturnsTheSameCoupon() {
        welfare.offer(new CouponWelfare.Offer(TEMPLATE, "满 100 减 10", 1000L, false, true));

        long first = controller.claim(buyer(SUBJECT), TEMPLATE,
                new CouponController.ClaimRequest("op-1", null)).getBody().couponId();
        long second = controller.claim(buyer(SUBJECT), TEMPLATE,
                new CouponController.ClaimRequest("op-1", null)).getBody().couponId();

        assertEquals(first, second);
        assertEquals(1, coupons.instances.size());
    }

    /**
     * Fails if a claim without the client's command key is accepted. The key is
     * the retry's only identity: without one a lost response cannot be retried
     * without risking a second coupon.
     */
    @Test
    void aClaimNeedsTheClientsCommandKey() {
        welfare.offer(new CouponWelfare.Offer(TEMPLATE, "满 100 减 10", 1000L, false, true));

        assertThrows(IllegalArgumentException.class,
                () -> controller.claim(buyer(SUBJECT), TEMPLATE,
                        new CouponController.ClaimRequest(" ", null)));
        assertThrows(IllegalArgumentException.class,
                () -> controller.claim(buyer(SUBJECT), TEMPLATE,
                        new CouponController.ClaimRequest(null, null)));
    }

    /**
     * Fails if an unknown template reaches the ledger as a 500. A template id
     * the deployment does not offer is a 404 the page can explain; the ledger's
     * own query would throw a Spring data-access exception instead.
     */
    @Test
    void anUnknownTemplateIsNotFound() {
        assertThrows(NoSuchElementException.class,
                () -> controller.claim(buyer(SUBJECT), 9_999_999L,
                        new CouponController.ClaimRequest("op-1", null)));
    }

    /**
     * Fails if a template the buyer may not claim is attempted anyway. The
     * page hides the button, but a client can still post: a spent budget or a
     * reached limit is a refusal with a reason, not a ledger exception.
     */
    @Test
    void aTemplateThatIsNotClaimableIsRefused() {
        welfare.offer(new CouponWelfare.Offer(TEMPLATE, "满 100 减 10", 1000L, true, false));

        assertThrows(IllegalStateException.class,
                () -> controller.claim(buyer(SUBJECT), TEMPLATE,
                        new CouponController.ClaimRequest("op-1", null)));
        assertEquals(0, coupons.instances.size());
    }

    /**
     * Fails if the per-subject limit is only enforced by the page hiding a
     * button. The ledger refuses the second claim; the controller must let that
     * refusal through rather than swallowing it.
     */
    @Test
    void theLedgersLimitIsNotOverridden() {
        welfare.offer(new CouponWelfare.Offer(LIMIT_ONE, "新客券", 500L, false, true));

        controller.claim(buyer(SUBJECT), LIMIT_ONE,
                new CouponController.ClaimRequest("op-1", null));

        assertThrows(IllegalStateException.class,
                () -> controller.claim(buyer(SUBJECT), LIMIT_ONE,
                        new CouponController.ClaimRequest("op-2", null)));
        assertEquals(1, coupons.instances.size());
    }

    /**
     * A read model whose list answers the test chooses, backed by the same
     * in-memory ledger the claim writes.
     *
     * <p>{@code owned} and {@code ownedBy} read the ledger, not a separate map:
     * a claim the controller just made must be visible to the read-back, and a
     * fake that could not see it would make every successful claim look like the
     * "claimed but unreadable" fault.
     */
    static final class FakeWelfare implements CouponWelfare {
        private final InMemoryCoupons ledger;
        private final List<Offer> offers = new ArrayList<>();
        Instant lastRead;

        FakeWelfare(InMemoryCoupons ledger) {
            this.ledger = ledger;
        }

        void owned(String subject, Owned coupon) {
            ledger.seed(coupon.instanceId(), subject, coupon.templateId(), coupon.status());
        }

        void offer(Offer offer) {
            offers.add(offer);
        }

        @Override
        public List<Offer> offers(String subjectId, Instant now) {
            lastRead = now;
            return List.copyOf(offers);
        }

        @Override
        public List<Owned> ownedBy(String subjectId, Instant now) {
            lastRead = now;
            return ledger.instancesOf(subjectId).stream()
                    .map(instance -> new Owned(instance.instanceId(), instance.templateId(),
                            "满 100 减 10", instance.status(), 1000L))
                    .toList();
        }

        @Override
        public Optional<Owned> owned(String subjectId, long instanceId, Instant now) {
            return ledger.find(instanceId)
                    .filter(instance -> instance.subjectId().equals(subjectId))
                    .map(instance -> new Owned(instance.instanceId(), instance.templateId(),
                            "满 100 减 10", instance.status(), 1000L));
        }
    }

    /** MySQL's role for the claim: the authority's rules, without the database. */
    static final class InMemoryCoupons implements CouponRepository {
        private final Map<Long, Instance> instances = new HashMap<>();
        private final Map<String, Long> byClaimKey = new HashMap<>();
        final List<String> claimSubjects = new ArrayList<>();
        private long next = 1;

        /** Seeds an instance the ledger did not write, for the read tests. */
        void seed(long instanceId, String subjectId, long templateId, String status) {
            instances.put(instanceId, new Instance(instanceId, subjectId, templateId, status, null));
            next = Math.max(next, instanceId + 1);
        }

        List<Instance> instancesOf(String subjectId) {
            return instances.values().stream()
                    .filter(instance -> instance.subjectId().equals(subjectId))
                    .sorted(java.util.Comparator.comparingLong(Instance::instanceId))
                    .toList();
        }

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
            claimSubjects.add(subjectId);
            long id = next++;
            instances.put(id, new Instance(id, subjectId, templateId, "AVAILABLE", null));
            byClaimKey.put(subjectId + "|" + templateId + "|" + idemKey, id);
            return id;
        }

        @Override
        public Optional<Instance> find(long instanceId) {
            return Optional.ofNullable(instances.get(instanceId));
        }

        @Override
        public boolean lock(long instanceId, long checkoutId, String operationId) {
            Instance instance = instances.get(instanceId);
            if (!"AVAILABLE".equals(instance.status())) {
                return false;
            }
            instances.put(instanceId, new Instance(instanceId, instance.subjectId(),
                    instance.templateId(), "LOCKED", checkoutId));
            return true;
        }

        @Override
        public boolean redeem(long instanceId, long checkoutId) {
            return false;
        }

        @Override
        public void release(long instanceId, long checkoutId, boolean expired) {
        }

        @Override
        public boolean compensationAllowed(long instanceId) {
            return false;
        }

        @Override
        public boolean claimCompensation(long refundId, long instanceId) {
            return false;
        }

        @Override
        public long issueReplacement(String subjectId, long templateId, String idemKey) {
            return insert(subjectId, templateId, idemKey);
        }

        @Override
        public int perSubjectLimit(long templateId) {
            return templateId == LIMIT_ONE ? 1 : 5;
        }

        @Override
        public long discountOf(long instanceId) {
            return 1000L;
        }

        @Override
        public boolean isExpired(long instanceId, Instant now) {
            return false;
        }

        @Override
        public List<Long> lockedFor(long checkoutId, String operationId) {
            return List.of();
        }
    }
}
