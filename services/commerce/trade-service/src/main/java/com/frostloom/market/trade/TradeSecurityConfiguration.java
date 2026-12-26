package com.frostloom.market.trade;

import com.frostloom.market.security.PrincipalContext;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.util.Collection;
import java.util.List;
import java.util.Map;
import org.springframework.beans.factory.ObjectProvider;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.core.convert.converter.Converter;
import org.springframework.security.authentication.AbstractAuthenticationToken;
import org.springframework.security.config.annotation.web.builders.HttpSecurity;
import org.springframework.security.config.annotation.web.configurers.AbstractHttpConfigurer;
import org.springframework.security.config.http.SessionCreationPolicy;
import org.springframework.security.core.GrantedAuthority;
import org.springframework.security.core.authority.SimpleGrantedAuthority;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.jwt.JwtDecoder;
import org.springframework.security.oauth2.server.resource.authentication.JwtAuthenticationToken;
import org.springframework.security.web.SecurityFilterChain;

/**
 * The trade service's request fence.
 *
 * <p>Probes and the scrape endpoint are anonymous: Kubernetes and Prometheus
 * call them with no credential, and a probe that 401s restarts the pod forever.
 *
 * <p>Business paths are open in local mode. With an identity provider
 * configured (a {@link JwtDecoder} bean exists), a valid bearer token is still
 * turned into a {@code PrincipalContext}; a request without one acts as the
 * local user through {@code PrincipalArgumentResolver}.
 */
@Configuration(proxyBeanMethods = false)
class TradeSecurityConfiguration {

    @Bean
    SecurityFilterChain tradeFilterChain(HttpSecurity http, ObjectProvider<JwtDecoder> jwtDecoder)
            throws Exception {
        boolean canVerifyTokens = jwtDecoder.getIfAvailable() != null;

        http.csrf(AbstractHttpConfigurer::disable)
                .sessionManagement(session -> session.sessionCreationPolicy(SessionCreationPolicy.STATELESS))
                .authorizeHttpRequests(requests -> {
                    requests.requestMatchers("/health/**", "/metrics").permitAll();
                    requests.anyRequest().permitAll();
                });

        if (canVerifyTokens) {
            http.exceptionHandling(exceptions -> exceptions
                    .authenticationEntryPoint((request, response, failure) ->
                            writeSecurityError(response, HttpServletResponse.SC_UNAUTHORIZED,
                                    "UNAUTHORIZED", "unauthorized"))
                    .accessDeniedHandler((request, response, failure) ->
                            writeSecurityError(response, HttpServletResponse.SC_FORBIDDEN,
                                    "FORBIDDEN", "forbidden")));
            // The converter is what turns the verified Jwt into a
            // PrincipalContext. Without it Spring maps only scopes, so every
            // caller arrives with no authorities.
            http.oauth2ResourceServer(oauth2 -> oauth2.jwt(jwt ->
                    jwt.jwtAuthenticationConverter(new TradePrincipalConverter())));
        }
        return http.build();
    }

    /** Security refusals use the same Java error envelope as the controllers. */
    private static void writeSecurityError(HttpServletResponse response, int status,
            String code, String message) throws IOException {
        response.setStatus(status);
        response.setContentType("application/json;charset=UTF-8");
        response.setHeader("Cache-Control", "no-store");
        response.getWriter().write("{\"error\":{\"code\":\"" + code + "\",\"message\":\""
                + message + "\"}}");
    }

    /**
     * Turns a verified JWT into the application's authentication.
     *
     * <p>Spring's default converter maps only scopes; this realm grants realm
     * roles, so without a converter every caller would arrive with no
     * authorities. The {@link PrincipalContext} travels in the details map,
     * which is where the argument resolver reads it.
     *
     * <p>This is the edge's converter, duplicated rather than shared: the
     * converter is a deployment's policy (which claims mean what), and the two
     * services are free to diverge. The resolver, which is pure mechanism, is
     * shared through the starter.
     */
    static final class TradePrincipalConverter implements Converter<Jwt, AbstractAuthenticationToken> {

        @Override
        public AbstractAuthenticationToken convert(Jwt jwt) {
            PrincipalContext principal = PrincipalContext.fromJwt(jwt);
            JwtAuthenticationToken token = new JwtAuthenticationToken(jwt,
                    authorities(principal), principal.subjectId());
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
}
