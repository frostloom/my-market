package com.frostloom.market.review;

/**
 * The purchase identity a submitted review carries into the analytics fact.
 *
 * <p>Review text is deliberately absent: the fact records the eligible
 * delivered line and its stable reference, never the buyer's prose.
 */
public record ReviewEligibility(
        long merchantOrderId, int lineNo, long productId, String reference) {
}
