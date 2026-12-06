package com.frostloom.market.review;

/**
 * What the buyer submits. There is deliberately no verified-purchase field:
 * the badge is a server fact, and a caller who could set it would make the
 * badge meaningless.
 */
public record ReviewContent(int rating, String text) {

    public ReviewContent {
        if (rating < 1 || rating > 5) {
            throw new IllegalArgumentException("rating must be between 1 and 5");
        }
        if (text == null || text.isBlank()) {
            throw new IllegalArgumentException("text must not be blank");
        }
    }
}
