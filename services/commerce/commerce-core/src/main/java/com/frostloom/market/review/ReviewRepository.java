package com.frostloom.market.review;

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

    Optional<Review> find(long reviewId);

    Optional<Review> findByLine(long orderId, long lineId);

    boolean moveStatus(long reviewId, String from, String to, long expectedVersion);

    boolean setVerified(long reviewId, boolean verified);

    boolean saveReply(long reviewId, String reply, long expectedVersion);
}
