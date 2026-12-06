package com.frostloom.market.merchant;

/**
 * The verified actor performing an action.
 *
 * <p>Built by the adapter from the token's principal, never from a request
 * body. {@code platformOperator} is derived from realm roles, so a shop role
 * or a body field can never set it.
 */
public record Actor(String subjectId, boolean platformOperator) {

    public Actor {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
    }
}
