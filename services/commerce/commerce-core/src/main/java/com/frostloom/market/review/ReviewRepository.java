package com.frostloom.market.review;

import java.util.List;
import java.util.Optional;

/**
 * Persistence port for reviews.
 *
 * <p>Every state change is conditional: the caller names the status it expects
 * to find and the version it read, and a row that has moved on matches
 * nothing. A zero-row update is a lost race, not a success.
 */
public interface ReviewRepository {

    Optional<Long> findByCommandKey(String subjectId, long orderId, long lineId, String idemKey);

    boolean existsForLine(long orderId, long lineId, String subjectId);

    long insert(Review review);

    /**
     * Inserts a review and records its committed submission fact in the same
     * transaction when the store supports an analytics outbox.
     */
    default long insert(Review review, ReviewEligibility eligibility) {
        return insert(review);
    }

    Optional<Review> find(long reviewId);

    Optional<Review> findByLine(long orderId, long lineId);

    /** The author's own reviews, newest first, every status. */
    List<Review> findBySubject(String subjectId);

    /** A shop's published reviews, newest first — what a buyer browsing reads. */
    List<Review> findPublishedForShop(long shopId);

    /** Published reviews for one product, newest first. */
    default List<Review> findPublishedForProduct(long productId) {
        return List.of();
    }

    /** One subject's review of a product, in any status. */
    default Optional<Review> findProductReviewBySubject(long productId, String subjectId) {
        return Optional.empty();
    }

    /** A shop's reviews in every status — what its merchant moderates against. */
    List<Review> findAllForShop(long shopId);

    /**
     * The platform's moderation queue: every shop's rows awaiting a decision.
     *
     * <p>Newest first. A platform operator is not a member of any shop, so the
     * per-shop queue above is not a route they can read; this is the read that
     * makes moderation discoverable rather than something an operator can only
     * do with an id they were handed out of band.
     */
    List<Review> findPendingModeration();

    boolean moveStatus(long reviewId, String from, String to, long expectedVersion);

    boolean setVerified(long reviewId, boolean verified);

    boolean saveReply(long reviewId, String reply, long expectedVersion);
}
