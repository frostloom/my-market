package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import com.frostloom.market.merchant.ShopMembershipRepository;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.review.PurchasedLine;
import com.frostloom.market.review.PurchasedLinePort;
import com.frostloom.market.review.Review;
import com.frostloom.market.review.ReviewContent;
import com.frostloom.market.review.ReviewEntitlementService;
import com.frostloom.market.review.ReviewRepository;
import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The review endpoints, called directly.
 *
 * <p>What is tested here is each handler's own decision: the buyer is the
 * verified subject, a merchant's reply is gated on membership of the review's
 * shop, and a moderation command needs the platform role. The filter chain is
 * a separate concern, covered by {@code ReviewHttpTest}.
 *
 * <p>Each test names the production change that would make it fail.
 */
class ReviewControllerTest {

    private static final long ORDER = 7001L;
    private static final long LINE = 70011L;
    private static final long SHOP = 10L;
    private static final String BUYER = "buyer-1";
    private static final String OWNER = "owner-1";
    private static final String OPERATOR = "operator-1";

    private final InMemoryReviews reviews = new InMemoryReviews();
    private final InMemoryPurchases purchases = new InMemoryPurchases();
    private final InMemoryMemberships memberships = new InMemoryMemberships();
    private final InMemoryAudit audit = new InMemoryAudit();
    private final ReviewEntitlementService service = new ReviewEntitlementService(
            reviews, purchases, new ShopMembershipService(memberships), audit);
    private final ReviewController controller = new ReviewController(service);

    private static PrincipalContext buyer(String subject, String... roles) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                roles.length == 0 ? List.of("customer") : List.of(roles),
                Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private static PrincipalContext principal(String subject, String... roles) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of(roles), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private void deliveredLine() {
        purchases.put(new PurchasedLine(ORDER, LINE, BUYER, SHOP, 1, 0, true));
    }

    /**
     * Fails if the submit is scoped to a body subject. The buyer is the token;
     * a body field would let one account review another's purchase.
     */
    @Test
    void aReviewViewCarriesItsCreatedAt() {
        Review stored = new Review(1L, BUYER, ORDER, LINE, SHOP, 5, "很好", true,
                Review.PUBLISHED, null, 1L, "cmd-1", "2026-12-01T00:00:00Z");

        assertEquals("2026-12-01T00:00:00Z", ReviewController.ReviewView.of(stored).createdAt());
    }

    @Test
    void aSubmitLandsOnTheVerifiedBuyer() {
        deliveredLine();

        ReviewController.ReviewView view = controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(5, "很好", "cmd-1", "stranger-1")).getBody();

        assertEquals(BUYER, reviews.find(view.reviewId()).orElseThrow().subjectId());
        assertEquals("PENDING_MODERATION", view.status());
        assertTrue(view.verifiedPurchase(), "the delivered line is the badge");
    }

    /** Fails if a submit without the client's command key is accepted. */
    @Test
    void aSubmitNeedsTheCommandKey() {
        deliveredLine();

        assertThrows(IllegalArgumentException.class, () -> controller.submit(buyer(BUYER), ORDER,
                LINE, new ReviewController.SubmitRequest(5, "很好", " ", null)));
    }

    /**
     * Fails if a rating outside 1..5 reaches the store. The domain's
     * constructor refuses it; the controller must not turn that into a 500 by
     * constructing a request record that cannot exist.
     */
    @Test
    void aRatingOutsideOneToFiveIsRefused() {
        deliveredLine();

        assertThrows(IllegalArgumentException.class, () -> controller.submit(buyer(BUYER), ORDER,
                LINE, new ReviewController.SubmitRequest(6, "很好", "cmd-1", null)));
        assertEquals(0, reviews.count());
    }

    /**
     * Fails if a line that was never delivered is reviewable. The purchase fact
     * is the entitlement, and the port is what supplies it.
     */
    @Test
    void anUndeliveredLineIsRefused() {
        purchases.put(new PurchasedLine(ORDER, LINE, BUYER, SHOP, 1, 0, false));

        assertThrows(IllegalStateException.class, () -> controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(5, "很好", "cmd-1", null)));
    }

    /**
     * Fails if another buyer can read someone else's review. The list is the
     * verified subject's, not an id the caller names.
     */
    @Test
    void myReviewsAreTheVerifiedBuyersOnly() {
        deliveredLine();
        controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(5, "很好", "cmd-1", null));

        assertTrue(controller.mine(buyer("someone-else")).getBody().isEmpty());
        assertEquals(1, controller.mine(buyer(BUYER)).getBody().size());
    }

    /**
     * Fails if the public shop listing shows a pending or hidden review. A
     * buyer browsing a shop reads published rows only.
     */
    @Test
    void aShopListingShowsPublishedOnly() {
        deliveredLine();
        long reviewId = controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(5, "很好", "cmd-1", null)).getBody().reviewId();

        assertTrue(controller.shopReviews(SHOP).getBody().isEmpty(),
                "a pending review is not public");

        controller.moderate(principal(OPERATOR, "platform-operator"), reviewId,
                new ReviewController.ModerateRequest("PUBLISH", null, 1L));
        assertEquals(1, controller.shopReviews(SHOP).getBody().size());

        controller.moderate(principal(OPERATOR, "platform-operator"), reviewId,
                new ReviewController.ModerateRequest("HIDE", "违规", 2L));
        assertTrue(controller.shopReviews(SHOP).getBody().isEmpty(),
                "a hidden review leaves the public listing");
    }

    /**
     * Fails if a non-operator can moderate. The role is read from the verified
     * principal; a body field cannot grant it.
     */
    @Test
    void moderationNeedsThePlatformRole() {
        deliveredLine();
        long reviewId = controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(1, "破损了", "cmd-1", null)).getBody().reviewId();

        assertThrows(ForbiddenException.class, () -> controller.moderate(
                principal(OWNER, "merchant-user"), reviewId,
                new ReviewController.ModerateRequest("PUBLISH", null, 1L)));
        assertEquals("PENDING_MODERATION", reviews.find(reviewId).orElseThrow().status());
    }

    /**
     * Fails if the merchant's queue is readable by a non-member. The queue
     * carries every review of that shop, pending and hidden included.
     */
    @Test
    void theMerchantQueueNeedsShopMembership() {
        deliveredLine();
        controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(5, "很好", "cmd-1", null));

        assertThrows(ForbiddenException.class,
                () -> controller.merchantQueue(principal(OWNER, "merchant-user"), SHOP));

        memberships.put(OWNER, SHOP, "OWNER");
        assertEquals(1, controller.merchantQueue(principal(OWNER, "merchant-user"), SHOP)
                .getBody().size());
    }

    /**
     * Fails if the platform queue is readable by a merchant, or if it lists
     * rows that are not awaiting a decision. It is the read that makes
     * moderation discoverable for an operator who belongs to no shop.
     */
    @Test
    void thePlatformQueueIsOperatorsOnlyAndPendingOnly() {
        deliveredLine();
        long reviewId = controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(5, "很好", "cmd-1", null)).getBody().reviewId();

        assertThrows(ForbiddenException.class,
                () -> controller.moderationQueue(principal(OWNER, "merchant-user")));
        assertEquals(1, controller.moderationQueue(principal(OPERATOR, "platform-operator"))
                .getBody().size());

        controller.moderate(principal(OPERATOR, "platform-operator"), reviewId,
                new ReviewController.ModerateRequest("PUBLISH", null, 1L));
        assertTrue(controller.moderationQueue(principal(OPERATOR, "platform-operator"))
                .getBody().isEmpty(), "a published review is no longer awaiting a decision");
    }

    /**
     * Fails if the merchant's reply writes the buyer's rating or text. The
     * reply is a separate field; a merchant editing criticism is the thing the
     * separate column exists to prevent.
     */
    @Test
    void aReplyLeavesTheBuyersContentAlone() {
        deliveredLine();
        long reviewId = controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(1, "破损了", "cmd-1", null)).getBody().reviewId();
        controller.moderate(principal(OPERATOR, "platform-operator"), reviewId,
                new ReviewController.ModerateRequest("PUBLISH", null, 1L));
        memberships.put(OWNER, SHOP, "OWNER");

        controller.reply(principal(OWNER, "merchant-user"), reviewId,
                new ReviewController.ReplyRequest("已为您补发", 2L));

        Review stored = reviews.find(reviewId).orElseThrow();
        assertEquals("已为您补发", stored.merchantReply());
        assertEquals(1, stored.rating());
        assertEquals("破损了", stored.text());
    }

    /**
     * Fails if the author cannot withdraw their own review. That is a different
     * command from moderation, and the author holds no platform role.
     */
    @Test
    void theAuthorMayWithdrawTheirOwnReview() {
        deliveredLine();
        long reviewId = controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(5, "很好", "cmd-1", null)).getBody().reviewId();

        controller.remove(buyer(BUYER), reviewId,
                new ReviewController.VersionRequest(1L));

        assertEquals("REMOVED", reviews.find(reviewId).orElseThrow().status());
    }

    /**
     * Fails if a merchant can remove a negative review through the route. The
     * service refuses; the controller must pass the actor, not a flag.
     */
    @Test
    void aMerchantCannotRemoveThroughTheRoute() {
        deliveredLine();
        long reviewId = controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(1, "破损了", "cmd-1", null)).getBody().reviewId();
        controller.moderate(principal(OPERATOR, "platform-operator"), reviewId,
                new ReviewController.ModerateRequest("PUBLISH", null, 1L));
        memberships.put(OWNER, SHOP, "OWNER");

        assertThrows(ForbiddenException.class, () -> controller.remove(
                principal(OWNER, "merchant-user"), reviewId,
                new ReviewController.VersionRequest(2L)));
        assertEquals("PUBLISHED", reviews.find(reviewId).orElseThrow().status());
    }

    /**
     * Fails if a stale moderation command is reported as success. The version
     * the moderator read is what the conditional write matches.
     */
    @Test
    void aStaleModerationVersionIsRefused() {
        deliveredLine();
        long reviewId = controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(5, "很好", "cmd-1", null)).getBody().reviewId();
        controller.moderate(principal(OPERATOR, "platform-operator"), reviewId,
                new ReviewController.ModerateRequest("PUBLISH", null, 1L));

        assertThrows(OptimisticLockException.class, () -> controller.moderate(
                principal(OPERATOR, "platform-operator"), reviewId,
                new ReviewController.ModerateRequest("HIDE", null, 1L)));
    }

    /** Fails if an unknown moderation action is silently treated as one of the known ones. */
    @Test
    void anUnknownModerationActionIsRefused() {
        deliveredLine();
        long reviewId = controller.submit(buyer(BUYER), ORDER, LINE,
                new ReviewController.SubmitRequest(5, "很好", "cmd-1", null)).getBody().reviewId();

        assertThrows(IllegalArgumentException.class, () -> controller.moderate(
                principal(OPERATOR, "platform-operator"), reviewId,
                new ReviewController.ModerateRequest("DELETE_FOREVER", null, 1L)));
        assertEquals("PENDING_MODERATION", reviews.find(reviewId).orElseThrow().status());
    }

    // ---- in-memory ports ----

    static final class InMemoryReviews implements ReviewRepository {
        private final Map<Long, Review> rows = new LinkedHashMap<>();
        private final Map<String, Long> commandKeys = new HashMap<>();
        private long next = 1;

        @Override
        public Optional<Long> findByCommandKey(String subjectId, long orderId, long lineId,
                String idemKey) {
            return Optional.ofNullable(commandKeys.get(
                    subjectId + "|" + orderId + "|" + lineId + "|" + idemKey));
        }

        @Override
        public boolean existsForLine(long orderId, long lineId, String subjectId) {
            return rows.values().stream().anyMatch(r -> r.orderId() == orderId
                    && r.lineId() == lineId && r.subjectId().equals(subjectId));
        }

        @Override
        public long insert(Review review) {
            long id = next++;
            Review stored = review.withId(id);
            rows.put(id, stored);
            commandKeys.put(stored.subjectId() + "|" + stored.orderId() + "|" + stored.lineId()
                    + "|" + review.commandKey(), id);
            return id;
        }

        @Override
        public Optional<Review> find(long reviewId) {
            return Optional.ofNullable(rows.get(reviewId));
        }

        @Override
        public Optional<Review> findByLine(long orderId, long lineId) {
            return rows.values().stream()
                    .filter(r -> r.orderId() == orderId && r.lineId() == lineId)
                    .findFirst();
        }

        @Override
        public List<Review> findBySubject(String subjectId) {
            return rows.values().stream()
                    .filter(r -> r.subjectId().equals(subjectId))
                    .sorted(Comparator.comparingLong(Review::id).reversed())
                    .toList();
        }

        @Override
        public List<Review> findPublishedForShop(long shopId) {
            return rows.values().stream()
                    .filter(r -> r.shopId() == shopId && "PUBLISHED".equals(r.status()))
                    .sorted(Comparator.comparingLong(Review::id).reversed())
                    .toList();
        }

        @Override
        public List<Review> findAllForShop(long shopId) {
            return rows.values().stream()
                    .filter(r -> r.shopId() == shopId)
                    .sorted(Comparator.comparingLong(Review::id).reversed())
                    .toList();
        }

        @Override
        public List<Review> findPendingModeration() {
            return rows.values().stream()
                    .filter(r -> Review.PENDING_MODERATION.equals(r.status()))
                    .sorted(Comparator.comparingLong(Review::id).reversed())
                    .toList();
        }

        @Override
        public boolean moveStatus(long reviewId, String from, String to, long expectedVersion) {
            Review current = rows.get(reviewId);
            if (current == null || !current.status().equals(from)
                    || current.version() != expectedVersion) {
                return false;
            }
            rows.put(reviewId, current.withStatus(to, expectedVersion + 1));
            return true;
        }

        @Override
        public boolean setVerified(long reviewId, boolean verified) {
            Review current = rows.get(reviewId);
            if (current == null) {
                return false;
            }
            rows.put(reviewId, current.withVerified(verified));
            return true;
        }

        @Override
        public boolean saveReply(long reviewId, String reply, long expectedVersion) {
            Review current = rows.get(reviewId);
            if (current == null || !"PUBLISHED".equals(current.status())
                    || current.version() != expectedVersion) {
                return false;
            }
            rows.put(reviewId, current.withReply(reply, expectedVersion + 1));
            return true;
        }

        int count() {
            return rows.size();
        }
    }

    static final class InMemoryPurchases implements PurchasedLinePort {
        private final Map<String, PurchasedLine> lines = new HashMap<>();

        void put(PurchasedLine line) {
            lines.put(line.orderId() + "|" + line.lineId(), line);
        }

        @Override
        public Optional<PurchasedLine> findLine(long orderId, long lineId) {
            return Optional.ofNullable(lines.get(orderId + "|" + lineId));
        }
    }

    static final class InMemoryMemberships implements ShopMembershipRepository {
        private final List<ShopMembership> rows = new ArrayList<>();

        void put(String subjectId, long shopId, String role) {
            rows.add(new ShopMembership(subjectId, shopId, role));
        }

        @Override
        public Optional<ShopMembership> find(String subjectId, long shopId) {
            return rows.stream()
                    .filter(m -> m.subjectId().equals(subjectId) && m.shopId() == shopId)
                    .findFirst();
        }
    }

    static final class InMemoryAudit implements AuditTrail {
        private final List<Entry> entries = new ArrayList<>();

        @Override
        public void record(Entry entry) {
            entries.add(entry);
        }

        @Override
        public List<Entry> entriesFor(String objectType, long objectId) {
            return entries.stream()
                    .filter(e -> e.objectType().equals(objectType) && e.objectId() == objectId)
                    .toList();
        }
    }
}
