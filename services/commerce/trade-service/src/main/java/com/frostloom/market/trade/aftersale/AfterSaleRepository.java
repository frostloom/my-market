package com.frostloom.market.trade.aftersale;

import java.util.List;
import java.util.Optional;

/** Persistence for after-sale requests and their budget. */
public interface AfterSaleRepository {

    /**
     * Takes the line's remaining budget and creates the request in one step.
     *
     * <p>The reservation and the insert must be one conditional write: reading
     * the remaining budget and inserting afterwards lets two concurrent requests
     * both pass a check only one should.
     *
     * <p>{@code commandKey} is the buyer's idempotency token. A retry carries
     * the same key and returns the original request; a genuinely new request
     * carries a new key. The key is not derived from the reason or quantity,
     * because two same-sized refunds are distinct commands.
     *
     * <p>{@code unitOffset} is how many of the line's units are already
     * occupied (reserved + refunded). The refund amount is computed from it so
     * two requests created before either settles claim different units.
     */
    long reserveAndCreate(long lineId, String subjectId, long shopId, int quantity, String reason,
            String commandKey, int unitOffset, long refundCents);

    /**
     * Creates a request carrying buyer-uploaded evidence references. The default
     * keeps in-memory test doubles that predate media support source-compatible;
     * the JDBC store persists the references.
     */
    default long reserveAndCreate(long lineId, String subjectId, long shopId, int quantity,
            String reason, String commandKey, int unitOffset, long refundCents,
            List<String> evidenceRefs) {
        return reserveAndCreate(lineId, subjectId, shopId, quantity, reason, commandKey,
                unitOffset, refundCents);
    }

    Optional<Request> find(long requestId);

    void save(Request request);

    /**
     * Saves a rejection and returns its units to the line's budget.
     *
     * <p>A rejection is the one transition that releases budget, and the release
     * must commit with the status: a status written without the release leaves
     * the units unspendable, and a release without the status lets the request
     * be rejected twice.
     */
    void saveRejecting(Request request);

    /** Units occupied by requests that have not released their budget. */
    int reservedQuantity(long lineId);

    /** Units whose refund actually succeeded. */
    int refundedQuantity(long lineId);

    void recordRefunded(long lineId, int quantity);

    void recordReversed(long requestId, long reversedCents);

    /** Coupons on the checkout with the compensation rule frozen at confirm. */
    default List<CheckoutCoupon> checkoutCoupons(long checkoutId) {
        return List.of();
    }

    /** Whether every unit of every line on the checkout has been refunded. */
    default boolean checkoutFullyRefunded(long checkoutId) {
        return false;
    }

    /**
     * Writes a coupon compensation intent for a successful refund. The insert
     * is idempotent on (refund, coupon), so a replayed terminal write keeps the
     * original snapshot.
     */
    default void recordCouponCompensation(long refundId, long checkoutId, long couponId,
            boolean frozenCompensable, boolean fullRefund, String status, Long replacementCouponId,
            String detail) {
    }

    /**
     * Updates a coupon compensation after the ledger confirms the outcome.
     * A failure leaves PENDING with the error detail for the sweep to retry.
     */
    default void updateCouponCompensation(long refundId, long couponId, String status,
            Long replacementCouponId, String detail) {
    }

    /** Pending intents for one refund, processed right after its success commits. */
    default List<CouponCompensationIntent> pendingCouponCompensationsFor(long refundId) {
        return List.of();
    }

    /** Pending intents across refunds, scanned by the background sweep. */
    default List<CouponCompensationIntent> pendingCouponCompensations(int limit) {
        return List.of();
    }

    /** One coupon frozen with the checkout. */
    record CheckoutCoupon(long couponId, boolean frozenCompensable) {
    }

    /** One pending coupon compensation and the frozen facts it is judged by. */
    record CouponCompensationIntent(long refundId, long checkoutId, long couponId,
            boolean frozenCompensable, boolean fullRefund) {
    }

    /** One after-sale request. */
    record Request(long requestId, long lineId, String subjectId, long shopId, int quantity,
            String reason, long refundCents, String status, long version, long reversedCents,
            long generation, List<String> evidenceRefs) {

        public Request {
            evidenceRefs = evidenceRefs == null ? List.of() : List.copyOf(evidenceRefs);
        }

        public Request(long requestId, long lineId, String subjectId, long shopId, int quantity,
                String reason, long refundCents, String status, long version, long reversedCents,
                long generation) {
            this(requestId, lineId, subjectId, shopId, quantity, reason, refundCents, status,
                    version, reversedCents, generation, List.of());
        }

        public Request withStatus(String newStatus, long newGeneration) {
            return new Request(requestId, lineId, subjectId, shopId, quantity, reason, refundCents,
                    newStatus, version, reversedCents, newGeneration, evidenceRefs);
        }

        public Request withReversed(long newReversedCents) {
            return new Request(requestId, lineId, subjectId, shopId, quantity, reason, refundCents,
                    status, version, newReversedCents, generation, evidenceRefs);
        }

        /**
         * The stable refund reference for this request, shared by Billing and
         * the channel. It is per-request, not per-(line, quantity): two
         * same-sized refunds on one line must not share an idempotency key.
         */
        public String refundRef() {
            return "mall-refund:" + requestId;
        }
    }
}
