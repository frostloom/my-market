package com.frostloom.market.review;

import java.util.List;

/**
 * A review of one delivered order line.
 *
 * <p>The record is the row: {@code status} and {@code version} are what a
 * conditional update matches, and {@code verifiedPurchase} is derived from the
 * purchase fact at submit and updated only by a refund fact — never by the
 * caller. The merchant reply is a separate field so replying cannot rewrite
 * the buyer's rating or text.
 */
public record Review(
        long id,
        String subjectId,
        long orderId,
        long lineId,
        long shopId,
        int rating,
        String text,
        boolean verifiedPurchase,
        String status,
        String merchantReply,
        long version,
        String commandKey,
        String createdAt,
        List<String> images) {

    public static final String PENDING_MODERATION = "PENDING_MODERATION";
    public static final String PUBLISHED = "PUBLISHED";
    public static final String HIDDEN = "HIDDEN";
    public static final String REJECTED = "REJECTED";
    public static final String REMOVED = "REMOVED";

    public Review {
        images = images == null ? List.of() : List.copyOf(images);
    }

    /** A review without photos, kept for callers that predate media support. */
    public Review(long id, String subjectId, long orderId, long lineId, long shopId, int rating,
            String text, boolean verifiedPurchase, String status, String merchantReply,
            long version, String commandKey, String createdAt) {
        this(id, subjectId, orderId, lineId, shopId, rating, text, verifiedPurchase, status,
                merchantReply, version, commandKey, createdAt, List.of());
    }

    public Review withId(long newId) {
        return new Review(newId, subjectId, orderId, lineId, shopId, rating, text,
                verifiedPurchase, status, merchantReply, version, commandKey, createdAt, images);
    }

    public Review withStatus(String newStatus, long newVersion) {
        return new Review(id, subjectId, orderId, lineId, shopId, rating, text,
                verifiedPurchase, newStatus, merchantReply, newVersion, commandKey, createdAt,
                images);
    }

    public Review withVerified(boolean verified) {
        return new Review(id, subjectId, orderId, lineId, shopId, rating, text,
                verified, status, merchantReply, version, commandKey, createdAt, images);
    }

    public Review withReply(String reply, long newVersion) {
        return new Review(id, subjectId, orderId, lineId, shopId, rating, text,
                verifiedPurchase, status, reply, newVersion, commandKey, createdAt, images);
    }
}
