package com.frostloom.market.account;

import java.util.Objects;
import java.util.Set;

/**
 * A customer's business profile, keyed by the Keycloak subject.
 *
 * <p>This record deliberately holds no credential. Keycloak is the only place
 * a password or token lives; Commerce stores the {@code subject_id} reference
 * and whatever business data the customer owns. A profile that carried a
 * password would become a second identity authority, which is exactly what the
 * plan forbids.
 *
 * <p>{@code platformRoles} holds realm roles only — customer, merchant-user,
 * platform-operator, admin. Shop-level roles (OWNER, STAFF) are resolved from
 * {@link ShopMembership} per request and never copied into a token, because a
 * membership can change while a JWT is still valid.
 */
public record CustomerProfile(
        String subjectId,
        String email,
        String displayName,
        Set<String> platformRoles) {

    public CustomerProfile {
        requireNonBlank(subjectId, "subjectId");
        requireNonBlank(email, "email");
        Objects.requireNonNull(platformRoles, "platformRoles");
        platformRoles = Set.copyOf(platformRoles);
    }

    public CustomerProfile(String subjectId, String email, String displayName) {
        this(subjectId, email, displayName, Set.of("customer"));
    }

    private static void requireNonBlank(String value, String name) {
        if (value == null || value.isBlank()) {
            throw new IllegalArgumentException(name + " must not be blank");
        }
    }
}
