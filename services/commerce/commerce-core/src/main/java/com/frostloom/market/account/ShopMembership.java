package com.frostloom.market.account;

/**
 * A subject's membership in a shop.
 *
 * <p>The role here is a shop role (OWNER, STAFF, …), never a platform role. It
 * is looked up per request so that removing a member takes effect immediately,
 * rather than waiting for a token to expire.
 */
public record ShopMembership(String subjectId, long shopId, String role) {

    public ShopMembership {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
        if (shopId <= 0) {
            throw new IllegalArgumentException("shopId must be positive");
        }
        if (role == null || role.isBlank()) {
            throw new IllegalArgumentException("role must not be blank");
        }
    }
}
