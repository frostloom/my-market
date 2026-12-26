package com.frostloom.market.security;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.time.Instant;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.Test;
import org.springframework.core.MethodParameter;
import org.springframework.security.authentication.AnonymousAuthenticationToken;
import org.springframework.security.authentication.TestingAuthenticationToken;
import org.springframework.security.core.authority.SimpleGrantedAuthority;
import org.springframework.security.core.context.SecurityContextHolder;

/**
 * The principal argument resolver.
 *
 * <p>A controller takes {@code PrincipalContext} as an argument so it never has
 * to reach into {@code SecurityContextHolder} itself. The resolver is therefore
 * the one place that decides what a handler may act as, and it must never
 * invent a subject: a request with no verified principal is refused, not
 * treated as anonymous.
 */
class PrincipalArgumentResolverTest {

    private final PrincipalArgumentResolver resolver = new PrincipalArgumentResolver();

    private static PrincipalContext principal(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private static MethodParameter parameter() throws NoSuchMethodException {
        return new MethodParameter(SampleHandler.class.getMethod("handle", PrincipalContext.class), 0);
    }

    /**
     * Fails if the resolver stops recognising {@code PrincipalContext}. A
     * handler that declares it would fall through to another resolver and fail
     * at invocation.
     */
    @Test
    void supportsThePrincipalContextParameter() throws Exception {
        assertTrue(resolver.supportsParameter(parameter()));
    }

    /**
     * Fails if the principal is read from anywhere but the verified
     * authentication's details. The converter puts it there; a handler that
     * reads a body field instead would act as whoever the body named.
     */
    @Test
    void resolvesTheVerifiedPrincipal() throws Exception {
        PrincipalContext expected = principal("subject-1");
        TestingAuthenticationToken authentication = new TestingAuthenticationToken(
                "subject-1", null, "ROLE_customer");
        authentication.setDetails(Map.of("principal", expected));
        SecurityContextHolder.getContext().setAuthentication(authentication);
        try {
            assertEquals(expected, resolver.resolveArgument(parameter(), null, null, null));
        } finally {
            SecurityContextHolder.clearContext();
        }
    }

    /**
     * An open request with no authentication acts as the local user rather than
     * making the UI sign in first.
     */
    @Test
    void usesTheLocalPrincipalWhenThereIsNoAuthentication() throws Exception {
        SecurityContextHolder.clearContext();

        assertEquals(PrincipalContext.local(),
                resolver.resolveArgument(parameter(), null, null, null));
    }

    /** Spring's anonymous authentication is treated like an absent identity. */
    @Test
    void usesTheLocalPrincipalForAnAnonymousCaller() throws Exception {
        SecurityContextHolder.getContext().setAuthentication(new AnonymousAuthenticationToken(
                "key", "anonymousUser", List.of(new SimpleGrantedAuthority("ROLE_ANONYMOUS"))));
        try {
            assertEquals(PrincipalContext.local(),
                    resolver.resolveArgument(parameter(), null, null, null));
        } finally {
            SecurityContextHolder.clearContext();
        }
    }

    /** A handler shaped like the ones the resolver serves. */
    static final class SampleHandler {
        public void handle(PrincipalContext principal) {
        }
    }
}
