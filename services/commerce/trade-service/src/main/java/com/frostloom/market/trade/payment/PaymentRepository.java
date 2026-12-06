package com.frostloom.market.trade.payment;

import java.util.Optional;

/** Persistence port for payment attempts, idempotent on the buyer's key. */
public interface PaymentRepository {

    Optional<PaymentAttempt> findByIdemKey(String subjectId, String idemKey);

    Optional<PaymentAttempt> findAttempt(long tradeId);

    /**
     * Inserts or updates the attempt and returns the stored row.
     *
     * <p>A new attempt is one with {@code tradeId == 0}; the store assigns its
     * id, so a concurrent insert cannot collide on a pre-read maximum.
     */
    PaymentAttempt save(PaymentAttempt attempt, String subjectId, String idemKey);

    int countSettled(long tradeId);

    String attemptStatus(long tradeId);
}
