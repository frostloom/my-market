package com.frostloom.market.review;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import com.frostloom.market.merchant.ShopMembershipService;
import java.util.Optional;

/**
 * Review entitlement and moderation.
 *
 * <p><b>Entitlement.</b> A review is keyed by a delivered order line. The
 * purchase fact comes from Trade, not from the request: the caller supplies a
 * rating and text, and the server decides whether the line was bought, by whom
 * and whether it was delivered. The verified-purchase badge is that fact, so a
 * caller cannot assert it.
 *
 * <p><b>One review per line.</b> The command key makes a retried submit return
 * the original review; a different key on the same line is a second review of
 * one purchase, which is refused. Refunds do not delete a review: a full refund
 * withdraws the badge (the purchase no longer stands), a partial one does not,
 * and neither is a moderation decision.
 *
 * <p><b>Moderation.</b> The seller may reply, and only the platform may hide,
 * reject or remove for moderation. The author may withdraw their own review —
 * that is a different command with a different outcome. A merchant erasing
 * criticism would make every rating meaningless, so the shop's membership is
 * checked against the review's shop and never confers moderation.
 *
 * <p>Every state change is a conditional write: a stale version loses rather
 * than overwriting a newer state, and a refused command writes no audit entry.
 */
import java.util.NoSuchElementException;

public final class ReviewEntitlementService {

    private final ReviewRepository reviews;
    private final PurchasedLinePort purchases;
    private final ShopMembershipService memberships;
    private final AuditTrail audit;

    public ReviewEntitlementService(ReviewRepository reviews, PurchasedLinePort purchases,
            ShopMembershipService memberships, AuditTrail audit) {
        this.reviews = reviews;
        this.purchases = purchases;
        this.memberships = memberships;
        this.audit = audit;
    }

    /**
     * Submits a review for a delivered line.
     *
     * <p>Order of checks: the command key first (a replay must not be refused
     * for being a duplicate), then the purchase fact (entitlement), then
     * ownership, then delivery, then the one-review-per-line rule.
     */
    public long submit(String subjectId, long orderId, long lineId, String idemKey,
            ReviewContent content) {
        requireSubject(subjectId);
        Optional<Long> replay = reviews.findByCommandKey(subjectId, orderId, lineId, idemKey);
        if (replay.isPresent()) {
            return replay.get();
        }
        PurchasedLine line = purchases.findLine(orderId, lineId)
                .orElseThrow(() -> new IllegalStateException(
                        "order " + orderId + " line " + lineId + " was never purchased"));
        if (!line.buyerSubjectId().equals(subjectId)) {
            throw new ForbiddenException(subjectId + " did not buy order " + orderId
                    + " line " + lineId);
        }
        if (!line.delivered()) {
            throw new IllegalStateException("order " + orderId + " line " + lineId
                    + " has not been delivered");
        }
        if (reviews.existsForLine(orderId, lineId, subjectId)) {
            throw new IllegalStateException("line " + lineId + " already has a review from "
                    + subjectId);
        }
        Review review = new Review(0L, subjectId, orderId, lineId, line.shopId(),
                content.rating(), content.text(), !line.fullyRefunded(),
                Review.PENDING_MODERATION, null, 1L, idemKey, "", content.images());
        ReviewEligibility eligibility = new ReviewEligibility(line.merchantOrderId(),
                line.lineNo(), line.productId(), "delivered-line:" + orderId + ":" + lineId);
        return reviews.insert(review, eligibility);
    }

    /**
     * Submits a verified-purchase review from a product page and publishes it
     * immediately. The product page only knows the product, so the line is
     * resolved from the buyer's newest delivered purchase of that product.
     * A replay returns the review already written for this buyer and product.
     */
    public long submitVerifiedProductReview(String subjectId, long productId, String idemKey,
            ReviewContent content) {
        requireSubject(subjectId);
        if (productId <= 0) {
            throw new IllegalArgumentException("productId must be positive");
        }
        if (idemKey == null || idemKey.isBlank()) {
            throw new IllegalArgumentException("a review needs the client's operation id");
        }
        Optional<Review> existing = reviews.findProductReviewBySubject(productId, subjectId);
        if (existing.isPresent()) {
            return existing.get().id();
        }
        PurchasedLine line = purchases.findDeliveredLineForProduct(subjectId, productId)
                .orElseThrow(() -> new IllegalStateException(
                        "verified purchase required: no delivered order line for product " + productId));
        if (line.fullyRefunded()) {
            throw new IllegalStateException("fully refunded purchase cannot be reviewed");
        }
        Review review = new Review(0L, subjectId, line.orderId(), line.lineId(), line.shopId(),
                content.rating(), content.text(), true, Review.PUBLISHED, null, 1L, idemKey, "",
                content.images());
        ReviewEligibility eligibility = new ReviewEligibility(line.merchantOrderId(),
                line.lineNo(), line.productId(), "delivered-line:" + line.orderId() + ":" + line.lineId());
        return reviews.insert(review, eligibility);
    }

    /** Published reviews for one product, newest first. */
    public java.util.List<Review> publishedForProduct(long productId) {
        if (productId <= 0) {
            throw new IllegalArgumentException("productId must be positive");
        }
        return reviews.findPublishedForProduct(productId);
    }

    /** One review, as its author or a platform operator may read it. */
    public Optional<Review> find(long reviewId) {
        return reviews.find(reviewId);
    }

    /** The buyer's own reviews, newest first. */
    public java.util.List<Review> byAuthor(String subjectId) {
        requireSubject(subjectId);
        return reviews.findBySubject(subjectId);
    }

    /**
     * A shop's reviews as a buyer reads them: published only.
     *
     * <p>Pending, hidden and rejected rows are not shown. A hidden review is
     * hidden from the public listing, not deleted — the author and the platform
     * can still read it, which is why this filter lives here and not in the
     * store's query.
     */
    public java.util.List<Review> publishedForShop(long shopId) {
        return reviews.findPublishedForShop(shopId);
    }

    /**
     * A shop's reviews as its merchant reads them: every status.
     *
     * <p>Gated on membership of that shop, read per request. A merchant sees
     * pending and hidden rows because the queue is what they moderate against;
     * they still cannot hide, reject or remove any of them.
     */
    public java.util.List<Review> forShopMerchant(String subjectId, long shopId) {
        if (!memberships.authorize(subjectId, shopId,
                com.frostloom.market.merchant.ShopPermission.VIEW_ORDERS).allowed()) {
            throw new ForbiddenException(subjectId + " is not a member of shop " + shopId);
        }
        return reviews.findAllForShop(shopId);
    }

    /**
     * The platform's moderation queue: every shop's pending reviews.
     *
     * <p>Operators only. A merchant's queue is per shop and needs membership;
     * this is the read that lets the platform find work without being handed an
     * id. It returns pending rows only — a published review is not awaiting a
     * decision, and listing it here would let an operator re-publish a hidden
     * one by accident.
     */
    public java.util.List<Review> pendingModeration(Actor actor) {
        requirePlatformOperator(actor);
        return reviews.findPendingModeration();
    }

    /** Publishes a pending review. Platform moderation only. */
    public void publish(long reviewId, Actor actor, long expectedVersion) {
        requirePlatformOperator(actor);
        Review review = requireReview(reviewId);
        move(review, Review.PENDING_MODERATION, Review.PUBLISHED, expectedVersion, "review.publish",
                actor.subjectId(), null);
    }

    /** Rejects a pending review. Terminal; a new submission is a new intent. */
    public void reject(long reviewId, Actor actor, String reason, long expectedVersion) {
        requirePlatformOperator(actor);
        Review review = requireReview(reviewId);
        move(review, Review.PENDING_MODERATION, Review.REJECTED, expectedVersion, "review.reject",
                actor.subjectId(), reason);
    }

    /** Hides a published review. Platform moderation only. */
    public void hide(long reviewId, Actor actor, String reason, long expectedVersion) {
        requirePlatformOperator(actor);
        Review review = requireReview(reviewId);
        move(review, Review.PUBLISHED, Review.HIDDEN, expectedVersion, "review.hide",
                actor.subjectId(), reason);
    }

    /**
     * Removes a review: the author's withdrawal, or platform moderation.
     *
     * <p>The author may withdraw from any non-terminal state; a platform
     * operator may remove for moderation. A merchant is neither, and its
     * membership confers nothing here.
     */
    public void remove(long reviewId, Actor actor, long expectedVersion) {
        Review review = requireReview(reviewId);
        boolean author = review.subjectId().equals(actor.subjectId());
        if (!author && !actor.platformOperator()) {
            throw new ForbiddenException(actor.subjectId()
                    + " is neither the review's author nor a platform operator");
        }
        String from = review.status();
        if (Review.REMOVED.equals(from)) {
            throw new IllegalStateException("review " + reviewId + " is already removed");
        }
        if (Review.REJECTED.equals(from)) {
            // A rejected review is already unpublished; removing it would move
            // a terminal state into another terminal state with no reader able
            // to tell which decision came first.
            throw new IllegalStateException("review " + reviewId + " was already rejected");
        }
        move(review, from, Review.REMOVED, expectedVersion, "review.remove", actor.subjectId(),
                author ? "author withdrawal" : "platform moderation");
    }

    /**
     * Adds the shop's reply.
     *
     * <p>The membership is checked against the review's own shop, and the reply
     * is a separate field: the buyer's rating and text are never written.
     */
    public void replyAsMerchant(long reviewId, Actor actor, String reply, long expectedVersion) {
        Review review = requireReview(reviewId);
        if (!memberships.authorize(actor.subjectId(), review.shopId(),
                com.frostloom.market.merchant.ShopPermission.VIEW_ORDERS).allowed()) {
            throw new ForbiddenException(actor.subjectId() + " is not a member of shop "
                    + review.shopId());
        }
        if (reply == null || reply.isBlank()) {
            throw new IllegalArgumentException("reply must not be blank");
        }
        if (!reviews.saveReply(reviewId, reply, expectedVersion)) {
            throw new OptimisticLockException("review " + reviewId
                    + " is not published at version " + expectedVersion);
        }
        audit.record(new AuditTrail.Entry(actor.subjectId(), "review", reviewId, "review.reply",
                null));
    }

    /**
     * Applies a refund fact to the line's review.
     *
     * <p>A full refund withdraws the badge because the purchase no longer
     * stands; a partial refund leaves a delivered purchase behind. Neither
     * changes the review's status — a refund is not a moderation decision.
     */
    public void applyRefundFact(long orderId, long lineId, int refundedUnits) {
        Optional<Review> review = reviews.findByLine(orderId, lineId);
        if (review.isEmpty()) {
            return;
        }
        Optional<PurchasedLine> line = purchases.findLine(orderId, lineId);
        if (line.isEmpty()) {
            // No purchase fact, no basis to change the badge; the review stands
            // as submitted rather than being silently rewritten.
            return;
        }
        reviews.setVerified(review.get().id(), refundedUnits < line.get().quantity());
    }

    private Review requireReview(long reviewId) {
        return reviews.find(reviewId)
                .orElseThrow(() -> new NoSuchElementException("no review " + reviewId));
    }

    private void move(Review review, String from, String to, long expectedVersion, String action,
            String actorSubjectId, String detail) {
        if (!review.status().equals(from)) {
            throw new IllegalStateException("review " + review.id() + " is " + review.status()
                    + ", not " + from);
        }
        if (!reviews.moveStatus(review.id(), from, to, expectedVersion)) {
            throw new OptimisticLockException("review " + review.id() + " moved from version "
                    + expectedVersion);
        }
        audit.record(new AuditTrail.Entry(actorSubjectId, "review", review.id(), action, detail));
    }

    private static void requirePlatformOperator(Actor actor) {
        if (!actor.platformOperator()) {
            throw new ForbiddenException(actor.subjectId() + " is not a platform operator");
        }
    }

    private static void requireSubject(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
    }
}
