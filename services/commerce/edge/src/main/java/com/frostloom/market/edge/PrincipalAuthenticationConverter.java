package com.frostloom.market.edge;

import com.frostloom.market.security.PrincipalContext;
import java.util.Collection;
import java.util.List;
import java.util.Map;
import org.springframework.core.convert.converter.Converter;
import org.springframework.security.authentication.AbstractAuthenticationToken;
import org.springframework.security.core.GrantedAuthority;
import org.springframework.security.core.authority.SimpleGrantedAuthority;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.server.resource.authentication.JwtAuthenticationToken;

/**
 * Turns a verified JWT into the application's authentication, keeping the
 * principal in the shape the rest of the platform uses.
 *
 * <p>Spring's default converter only maps scopes. This realm grants realm
 * roles, so without a converter every authenticated caller would arrive with
 * no authorities and every authorization check would fail closed for the wrong
 * reason.
 *
 * <p>The {@link PrincipalContext} is stored as the token's principal, so a
 * controller can take it as an argument instead of re-reading claims.
 */
final class PrincipalAuthenticationConverter
        implements Converter<Jwt, AbstractAuthenticationToken> {

    @Override
    public AbstractAuthenticationToken convert(Jwt jwt) {
        PrincipalContext principal = PrincipalContext.fromJwt(jwt);
        JwtAuthenticationToken token =
                new JwtAuthenticationToken(jwt, authorities(principal), principal.subjectId());
        // Spring's JwtAuthenticationToken does not expose a mutable attribute
        // map, so the principal travels in the details map instead, which
        // handlers reach through authentication.getDetails().
        token.setDetails(Map.of("principal", principal));
        return token;
    }

    private static Collection<GrantedAuthority> authorities(PrincipalContext principal) {
        return principal.platformRoles().stream()
                .map(role -> new SimpleGrantedAuthority("ROLE_" + role))
                .map(GrantedAuthority.class::cast)
                .toList();
    }

    /** The platform roles a subject holds, for a handler that needs the list. */
    static List<String> rolesOf(PrincipalContext principal) {
        return principal.platformRoles();
    }
}
