package com.frostloom.market.trade.aftersale;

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

    /** One after-sale request. */
    record Request(long requestId, long lineId, String subjectId, long shopId, int quantity,
            String reason, long refundCents, String status, long version, long reversedCents,
            long generation) {

        public Request withStatus(String newStatus, long newGeneration) {
            return new Request(requestId, lineId, subjectId, shopId, quantity, reason, refundCents,
                    newStatus, version, reversedCents, newGeneration);
        }

        public Request withReversed(long newReversedCents) {
            return new Request(requestId, lineId, subjectId, shopId, quantity, reason, refundCents,
                    status, version, newReversedCents, generation);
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
