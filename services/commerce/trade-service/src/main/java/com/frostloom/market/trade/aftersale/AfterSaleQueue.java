package com.frostloom.market.trade.aftersale;

import java.util.List;

/**
 * The after-sale requests an operator may have to act on.
 *
 * <p>A request sits in one of three places that are not finished: the merchant
 * has not answered ({@code REQUESTED}), the merchant approved but the channel
 * has not paid ({@code REFUNDING}), or the channel's answer was lost
 * ({@code REFUND_UNKNOWN}). Everything else — SUCCEEDED, REJECTED, CANCELLED —
 * is a result, and a result is not work.
 *
 * <p>This is a read for the platform, not for the merchant: a merchant's view
 * of their own shop's after-sales is a different scope and would be a different
 * query. An operator is not a member of any shop, so without this read the
 * requests are only reachable by id.
 */
public interface AfterSaleQueue {

    /** Open requests, oldest first, so the longest wait is at the top. */
    List<Entry> open(String state, int limit);

    /**
     * One open request as the operator sees it.
     *
     * <p>{@code version} is the request's version, which an arbitration must
     * send back; {@code generation} is the execution lease a refund carries.
     * They are different numbers because they guard different writes.
     */
    record Entry(long requestId, long lineId, long shopId, String subjectId, String productName,
            int quantity, long refundCents, String reason, String status, long version,
            long generation, String createdAt, List<String> evidenceRefs) {

        public Entry {
            evidenceRefs = evidenceRefs == null ? List.of() : List.copyOf(evidenceRefs);
        }

        public Entry(long requestId, long lineId, long shopId, String subjectId, String productName,
                int quantity, long refundCents, String reason, String status, long version,
                long generation, String createdAt) {
            this(requestId, lineId, shopId, subjectId, productName, quantity, refundCents, reason,
                    status, version, generation, createdAt, List.of());
        }
    }
}
