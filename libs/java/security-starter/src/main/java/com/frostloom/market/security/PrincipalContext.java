package com.frostloom.market.security;

import java.time.Instant;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.stream.Collectors;
import org.springframework.security.oauth2.jwt.Jwt;

/**
 * A verified caller's identity, derived only from a JWT that Spring Security's
 * resource server has already validated.
 *
 * <p>This is the Java counterpart of {@code libs/go/authcontext.Principal} and
 * must agree with it field for field: a token minted for one implementation and
 * read by the other yields the same subject, the same platform roles and the
 * same service-account flag.
 *
 * <p>Nothing here comes from the request body. A handler that has a
 * {@code PrincipalContext} must not also read a subject id from the payload:
 * the payload is what the caller chose to send, and the whole point of
 * verifying a token is to stop trusting that.
 */
public record PrincipalContext(
        String subjectId,
        String issuer,
        List<String> platformRoles,
        Instant expiresAt,
        boolean serviceAccount) {

    /**
     * The closed set of realm roles. Keycloak also puts bookkeeping roles
     * (offline_access, uma_authorization) in {@code realm_access}, and shop
     * roles belong to domain data resolved per request — none of them are
     * platform roles, and none of them survive this filter.
     */
    private static final List<String> PLATFORM_ROLE_LIST =
            List.of("customer", "merchant-user", "platform-operator", "admin");

    private static final Set<String> PLATFORM_ROLES = Set.copyOf(PLATFORM_ROLE_LIST);

    /** The stable subject used when no access token is present. */
    public static final String LOCAL_SUBJECT = "local-user";

    private static final String SERVICE_ACCOUNT_PREFIX = "service-account-";

    public PrincipalContext {
        platformRoles = List.copyOf(platformRoles);
    }

    /**
     * Maps an already-verified JWT to a principal.
     *
     * <p>Verification is not repeated here. The resource server has checked
     * signature, issuer, audience and expiry before this is called; this method
     * only reshapes claims it can trust.
     *
     * @throws IllegalArgumentException if the token has no subject. A token
     *     without one identifies nobody, and returning an empty principal would
     *     let it act as an anonymous caller.
     */
    public static PrincipalContext fromJwt(Jwt jwt) {
        if (jwt == null) {
            throw new IllegalArgumentException("cannot derive a principal from a null token");
        }
        String subject = jwt.getSubject();
        if (subject == null || subject.isBlank()) {
            throw new IllegalArgumentException("token has no subject");
        }
        return new PrincipalContext(
                subject,
                jwt.getClaimAsString("iss"),
                platformRoles(jwt),
                jwt.getExpiresAt(),
                isServiceAccount(jwt));
    }

    private static List<String> platformRoles(Jwt jwt) {
        Map<String, Object> realmAccess = jwt.getClaim("realm_access");
        if (realmAccess == null) {
            return List.of();
        }
        Object raw = realmAccess.get("roles");
        if (!(raw instanceof List<?> roles)) {
            return List.of();
        }
        return roles.stream()
                .filter(String.class::isInstance)
                .map(String.class::cast)
                .filter(PLATFORM_ROLES::contains)
                .distinct()
                .toList();
    }

    private static boolean isServiceAccount(Jwt jwt) {
        String username = jwt.getClaimAsString("preferred_username");
        return username != null && username.startsWith(SERVICE_ACCOUNT_PREFIX);
    }

    /**
     * The open local identity used when a request carries no verified token.
     *
     * <p>It holds every platform role so the local UI can exercise buyer,
     * merchant and operations surfaces without signing in.
     */
    public static PrincipalContext local() {
        return new PrincipalContext(LOCAL_SUBJECT, "local", PLATFORM_ROLE_LIST,
                Instant.parse("9999-12-31T23:59:59Z"), false);
    }

    /** The roles as a set, for authorization checks. */
    public Set<String> roleSet() {
        return platformRoles.stream().collect(Collectors.toUnmodifiableSet());
    }
}
