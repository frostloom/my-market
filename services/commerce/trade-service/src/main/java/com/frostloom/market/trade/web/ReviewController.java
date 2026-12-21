package com.frostloom.market.trade.web;

import com.frostloom.market.merchant.Actor;
import com.frostloom.market.review.Review;
import com.frostloom.market.review.ReviewContent;
import com.frostloom.market.review.ReviewEntitlementService;
import com.frostloom.market.security.PrincipalContext;
import java.util.List;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * Reviews: the buyer's own, a shop's public list, and the merchant's queue.
 *
 * <p>Three audiences on one resource, and each one sees something different:
 *
 * <ul>
 *   <li>the author sees their own reviews in every status — a hidden review is
 *       hidden from the public, not from the person who wrote it;
 *   <li>anyone browsing a shop sees that shop's <em>published</em> reviews;
 *   <li>the shop's merchant sees every status, because that is the queue they
 *       answer from. Membership of the review's shop is checked per request.
 * </ul>
 *
 * <p>Every command takes its actor from the verified principal. The submit's
 * buyer is the token's subject — the body has no subject field at all. Moderation
 * needs the platform role; a merchant's reply needs membership of the review's
 * own shop and is checked by the service against the row, never a body field.
 *
 * <p>This lives in trade-service rather than the edge because the entitlement
 * is keyed by Trade's delivered-line fact. The adapter supplies that fact from
 * the fulfilment tables it owns; a cross-authority join would be the alternative
 * and is forbidden.
 */
@RestController
// Gated on both keys the service needs: Trade's own datasource for the
// delivered-line fact, and the core ledger connection for the review table.
// A controller wired with only one of the two would fail the context on the
// other's missing bean — the review store is absent without the ledger, and
// the purchase port is absent without a datasource. `@ConditionalOnBean` is
// not usable here: on a component-scanned controller it is evaluated before
// the configuration beans are registered, so it silently removes the endpoint
// even when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@org.springframework.context.annotation.Conditional(
        com.frostloom.market.trade.CouponLedgerConfigured.class)
@RequestMapping("/api")
public class ReviewController {

    private final ReviewEntitlementService reviews;

    public ReviewController(ReviewEntitlementService reviews) {
        this.reviews = reviews;
    }

    /**
     * Submits a review for one of the buyer's delivered lines.
     *
     * <p>{@code operationId} is the client's command key: a retried submit
     * returns the review it already wrote. A different key on the same line is
     * refused, because one line has one review.
     */
    @PostMapping("/orders/{orderId}/lines/{lineId}/reviews")
    public ResponseEntity<ReviewView> submit(PrincipalContext principal, @PathVariable long orderId,
            @PathVariable long lineId, @RequestBody SubmitRequest request) {
        String operationId = request.operationId();
        if (operationId == null || operationId.isBlank()) {
            throw new IllegalArgumentException("a review needs the client's operation id");
        }
        long reviewId = reviews.submit(principal.subjectId(), orderId, lineId, operationId,
                new ReviewContent(request.rating(), request.text(), request.images()));
        return ResponseEntity.status(HttpStatus.CREATED).body(ReviewView.of(require(reviewId)));
    }

    /** The buyer's own reviews, every status. */
    @GetMapping("/me/reviews")
    public ResponseEntity<List<ReviewView>> mine(PrincipalContext principal) {
        return ResponseEntity.ok(reviews.byAuthor(principal.subjectId()).stream()
                .map(ReviewView::of).toList());
    }

    /** A shop's published reviews, as any signed-in buyer reads them. */
    @GetMapping("/shops/{shopId}/reviews")
    public ResponseEntity<List<ReviewView>> shopReviews(@PathVariable long shopId) {
        return ResponseEntity.ok(reviews.publishedForShop(shopId).stream()
                .map(ReviewView::of).toList());
    }

    /** The shop's moderation queue: every status. Its merchants only. */
    @GetMapping("/shops/{shopId}/reviews/queue")
    public ResponseEntity<List<ReviewView>> merchantQueue(PrincipalContext principal,
            @PathVariable long shopId) {
        return ResponseEntity.ok(reviews.forShopMerchant(principal.subjectId(), shopId).stream()
                .map(ReviewView::of).toList());
    }

    /**
     * The platform's queue: every shop's pending reviews.
     *
     * <p>Operators only. A merchant cannot read it — their queue is per shop and
     * gated on membership — and an operator is not a member of any shop, so
     * this is the read that makes moderation discoverable.
     */
    @GetMapping("/reviews/queue")
    public ResponseEntity<List<ReviewView>> moderationQueue(PrincipalContext principal) {
        return ResponseEntity.ok(reviews.pendingModeration(actor(principal)).stream()
                .map(ReviewView::of).toList());
    }

    /**
     * Publishes, rejects or hides a review. Platform moderation only.
     *
     * <p>The action is explicit and unknown ones are refused: a route that
     * defaulted to "publish" would turn a typo into a publication.
     */
    @PostMapping("/reviews/{reviewId}/moderation")
    public ResponseEntity<ReviewView> moderate(PrincipalContext principal,
            @PathVariable long reviewId, @RequestBody ModerateRequest request) {
        Actor actor = actor(principal);
        long expectedVersion = request.expectedVersion();
        switch (request.action() == null ? "" : request.action()) {
            case "PUBLISH" -> reviews.publish(reviewId, actor, expectedVersion);
            case "REJECT" -> reviews.reject(reviewId, actor, request.reason(), expectedVersion);
            case "HIDE" -> reviews.hide(reviewId, actor, request.reason(), expectedVersion);
            default -> throw new IllegalArgumentException(
                    "unknown moderation action: " + request.action());
        }
        return ResponseEntity.ok(ReviewView.of(require(reviewId)));
    }

    /** The shop's reply. Membership of the review's shop is checked by the service. */
    @PostMapping("/reviews/{reviewId}/reply")
    public ResponseEntity<ReviewView> reply(PrincipalContext principal, @PathVariable long reviewId,
            @RequestBody ReplyRequest request) {
        reviews.replyAsMerchant(reviewId, actor(principal), request.reply(),
                request.expectedVersion());
        return ResponseEntity.ok(ReviewView.of(require(reviewId)));
    }

    /**
     * Removes a review: the author's withdrawal, or platform moderation.
     *
     * <p>One route for both because the outcome is the same row state; who may
     * call it is the service's decision, made from the review's own author and
     * the actor's platform role.
     */
    @DeleteMapping("/reviews/{reviewId}")
    public ResponseEntity<Void> remove(PrincipalContext principal, @PathVariable long reviewId,
            @RequestBody VersionRequest request) {
        reviews.remove(reviewId, actor(principal), request.expectedVersion());
        return ResponseEntity.noContent().build();
    }

    /**
     * The acting identity, derived from the verified token.
     *
     * <p>{@code platformOperator} comes from the realm roles and nowhere else.
     */
    private static Actor actor(PrincipalContext principal) {
        return new Actor(principal.subjectId(), principal.roleSet().contains("platform-operator")
                || principal.roleSet().contains("admin"));
    }

    private Review require(long reviewId) {
        return reviews.find(reviewId)
                .orElseThrow(() -> new NoSuchElementException("no review " + reviewId));
    }

    /** A submit. There is no subject field: the buyer is the token. */
    public record SubmitRequest(int rating, String text, String operationId, String subjectId,
            List<String> images) {
        public SubmitRequest(int rating, String text, String operationId, String subjectId) {
            this(rating, text, operationId, subjectId, List.of());
        }
    }

    /** A moderation command at the version the moderator read. */
    public record ModerateRequest(String action, String reason, long expectedVersion) {
    }

    /** The shop's reply at the version it read. */
    public record ReplyRequest(String reply, long expectedVersion) {
    }

    /** The version the caller read. */
    public record VersionRequest(long expectedVersion) {
    }

    /**
     * A review as its readers see it.
     *
     * <p>The author's subject id is not in the response: a public listing would
     * then publish which account bought which line. The shop and the line are
     * enough for every reader to place the review.
     */
    public record ReviewView(long reviewId, long orderId, long lineId, long shopId, int rating,
            String text, boolean verifiedPurchase, String status, String merchantReply,
            long version, String createdAt, List<String> images) {

        static ReviewView of(Review review) {
            return new ReviewView(review.id(), review.orderId(), review.lineId(), review.shopId(),
                    review.rating(), review.text(), review.verifiedPurchase(), review.status(),
                    review.merchantReply(), review.version(), review.createdAt(), review.images());
        }
    }
}
