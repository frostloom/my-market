package com.frostloom.market.edge;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.Test;
import org.springframework.security.core.GrantedAuthority;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.server.resource.authentication.JwtAuthenticationToken;

/**
 * The converter is the join between the verified token and Spring Security's
 * authorization. Getting it wrong is silent: every request authenticates, and
 * then every role check fails or, worse, passes for the wrong role.
 */
class PrincipalAuthenticationConverterTest {

    private final PrincipalAuthenticationConverter converter = new PrincipalAuthenticationConverter();

    private static Jwt jwt(Map<String, Object> claims) {
        Jwt.Builder builder = Jwt.withTokenValue("token")
                .header("alg", "RS256")
                .issuedAt(Instant.parse("2026-12-05T12:00:00Z"))
                .expiresAt(Instant.parse("2026-12-05T12:05:00Z"));
        claims.forEach(builder::claim);
        return builder.build();
    }

    @Test
    void realmRolesBecomeSpringAuthorities() {
        Jwt token = jwt(Map.of(
                "sub", "customer-1",
                "realm_access", Map.of("roles", List.of("customer", "merchant-user"))));

        JwtAuthenticationToken auth = (JwtAuthenticationToken) converter.convert(token);

        List<String> authorities = auth.getAuthorities().stream()
                .map(GrantedAuthority::getAuthority)
                .sorted()
                .toList();
        assertEquals(List.of("ROLE_customer", "ROLE_merchant-user"), authorities);
    }

    @Test
    void principalContextIsAttachedAndNamedBySubject() {
        Jwt token = jwt(Map.of(
                "sub", "customer-1",
                "realm_access", Map.of("roles", List.of("customer"))));

        JwtAuthenticationToken auth = (JwtAuthenticationToken) converter.convert(token);

        assertEquals("customer-1", auth.getName());
        assertTrue(auth.getDetails() instanceof Map<?, ?>, "details must carry the principal");
        Map<?, ?> details = (Map<?, ?>) auth.getDetails();
        assertTrue(details.get("principal") instanceof PrincipalContext);
        PrincipalContext principal = (PrincipalContext) details.get("principal");
        assertEquals("customer-1", principal.subjectId());
    }

    /** A token with no realm roles must yield no authorities, not a default one. */
    @Test
    void tokenWithoutRolesGrantsNothing() {
        Jwt token = jwt(Map.of("sub", "customer-1"));

        JwtAuthenticationToken auth = (JwtAuthenticationToken) converter.convert(token);

        assertTrue(auth.getAuthorities().isEmpty());
        assertFalse(auth.getAuthorities().stream()
                .anyMatch(a -> a.getAuthority().equals("ROLE_admin")));
    }
}
