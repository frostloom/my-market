package com.frostloom.market.security;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.time.Instant;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.Test;
import org.springframework.security.oauth2.jwt.Jwt;

/**
 * The Java half of the Principal Context contract.
 *
 * <p>It has to agree with the Go verifier, because a token minted for one and
 * read by the other must yield the same identity. The fields here mirror
 * {@code libs/go/authcontext.Principal}: the same subject, the same four
 * platform roles, the same service-account flag.
 */
class PrincipalContextTest {

    private static Jwt jwt(Map<String, Object> claims) {
        Jwt.Builder builder = Jwt.withTokenValue("token")
                .header("alg", "RS256")
                .issuedAt(Instant.parse("2026-12-05T12:00:00Z"))
                .expiresAt(Instant.parse("2026-12-05T12:05:00Z"));
        claims.forEach(builder::claim);
        return builder.build();
    }

    private static Jwt customerJwt() {
        return jwt(Map.of(
                "iss", "http://127.0.0.1:8080/realms/my-market",
                "sub", "customer-1",
                "aud", List.of("my-market-api", "account"),
                "realm_access", Map.of("roles", List.of("customer", "merchant-user"))));
    }

    @Test
    void mapsTheSameFieldsAsTheGoVerifier() {
        PrincipalContext principal = PrincipalContext.fromJwt(customerJwt());

        assertEquals("customer-1", principal.subjectId());
        assertEquals("http://127.0.0.1:8080/realms/my-market", principal.issuer());
        assertEquals(List.of("customer", "merchant-user"), principal.platformRoles());
        assertFalse(principal.serviceAccount());
    }

    /**
     * Only the four platform roles survive. offline_access and
     * uma_authorization are Keycloak bookkeeping, a shop role in the token
     * must not become a platform role, and mfa-required is the browser flow's
     * marker — it authorizes nothing, so it must not reach a role check.
     */
    @Test
    void keepsOnlyPlatformRoles() {
        Jwt token = jwt(Map.of(
                "sub", "customer-1",
                "realm_access", Map.of("roles",
                        List.of("customer", "offline_access", "uma_authorization", "OWNER",
                                "admin", "mfa-required"))));

        assertEquals(List.of("customer", "admin"), PrincipalContext.fromJwt(token).platformRoles());
    }

    @Test
    void recognisesServiceAccounts() {
        Jwt token = jwt(Map.of(
                "sub", "329d073a",
                "preferred_username", "service-account-commerce-edge-service"));

        assertTrue(PrincipalContext.fromJwt(token).serviceAccount());
    }

    /** A token without a subject has no identity, so mapping it is an error. */
    @Test
    void rejectsTokenWithoutSubject() {
        Jwt token = jwt(Map.of("preferred_username", "someone"));
        assertThrows(IllegalArgumentException.class, () -> PrincipalContext.fromJwt(token));
    }

    /** The platform role set is the contract; an unknown role never maps. */
    @Test
    void unknownRealmRoleIsDropped() {
        Jwt token = jwt(Map.of(
                "sub", "customer-1",
                "realm_access", Map.of("roles", List.of("superuser", "customer"))));

        assertEquals(List.of("customer"), PrincipalContext.fromJwt(token).platformRoles());
    }

    /** No token means no principal; callers must not get an anonymous one. */
    @Test
    void rejectsNullToken() {
        assertThrows(IllegalArgumentException.class, () -> PrincipalContext.fromJwt(null));
    }
}
