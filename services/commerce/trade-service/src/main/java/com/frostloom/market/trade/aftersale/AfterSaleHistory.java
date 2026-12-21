package com.frostloom.market.trade.aftersale;

import java.util.List;
import java.util.Optional;

/**
 * Reads after-sale history for the buyer who filed it and the shop that owns it.
 *
 * <p>The platform queue is the open work list; this read answers "what
 * happened to my requests" and "what requests does my shop have", including
 * finished states. Both queries scope by the caller's identity: a buyer sees
 * requests with their {@code subject_id}, and a shop sees requests with its
 * {@code shop_id}. A request outside that scope reads as absent.
 */
public interface AfterSaleHistory {

    /** The buyer's requests, newest first. */
    List<Entry> forSubject(String subjectId, int limit);

    /**
     * One buyer's requests for one order (checkout id), newest first.
     *
     * <p>The default keeps test doubles that model only a subject-wide table
     * source-compatible; production filters by the order's lines in SQL.
     */
    default List<Entry> forSubjectOrder(String subjectId, long orderId, int limit) {
        return forSubject(subjectId, limit);
    }

    /** One of the buyer's requests, or empty when it is not theirs. */
    Optional<Entry> findForSubject(long requestId, String subjectId);

    /** A shop's requests, newest first. */
    List<Entry> forShop(long shopId, int limit);

    /** One of the shop's requests, or empty when it belongs to another shop. */
    Optional<Entry> findForShop(long requestId, long shopId);

    /** One after-sale request as its buyer or shop sees it. */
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
