package com.frostloom.market.review;

import com.frostloom.market.media.MediaReferences;
import java.util.List;

/**
 * What the buyer submits. There is deliberately no verified-purchase field:
 * the badge is a server fact, and a caller who could set it would make the
 * badge meaningless.
 */
public record ReviewContent(int rating, String text, List<String> images) {

    public ReviewContent(int rating, String text) {
        this(rating, text, List.of());
    }

    public ReviewContent {
        if (rating < 1 || rating > 5) {
            throw new IllegalArgumentException("rating must be between 1 and 5");
        }
        if (text == null || text.isBlank()) {
            throw new IllegalArgumentException("text must not be blank");
        }
        images = MediaReferences.normalize(images, MediaReferences.MAX_REFERENCES);
    }
}
