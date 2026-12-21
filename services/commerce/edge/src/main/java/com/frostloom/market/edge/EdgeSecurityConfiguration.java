package com.frostloom.market.edge;

import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import org.springframework.beans.factory.ObjectProvider;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.security.config.annotation.web.builders.HttpSecurity;
import org.springframework.security.config.annotation.web.configurers.AbstractHttpConfigurer;
import org.springframework.security.config.http.SessionCreationPolicy;
import org.springframework.http.HttpMethod;
import org.springframework.security.oauth2.jwt.JwtDecoder;
import org.springframework.security.web.SecurityFilterChain;

/**
 * The edge's request fence.
 *
 * <p>Probes and the scrape endpoint are anonymous: Kubernetes and Prometheus
 * call them with no credential, and a probe that 401s restarts the pod
 * forever.
 *
 * <p>Everything else is fail-closed. With an identity provider configured
 * (a {@link JwtDecoder} bean exists), a request needs a verified token. Without
 * one, every non-probe request is denied rather than allowed — a service that
 * cannot verify identity must not pretend that it can.
 */
@Configuration(proxyBeanMethods = false)
class EdgeSecurityConfiguration {

    @Bean
    SecurityFilterChain edgeFilterChain(HttpSecurity http, ObjectProvider<JwtDecoder> jwtDecoder)
            throws Exception {
        boolean canVerifyTokens = jwtDecoder.getIfAvailable() != null;

        http.csrf(AbstractHttpConfigurer::disable)
                .sessionManagement(session -> session.sessionCreationPolicy(SessionCreationPolicy.STATELESS))
                .authorizeHttpRequests(requests -> {
                    requests.requestMatchers("/health/**", "/metrics").permitAll();
                    // Product media URLs are opaque capability URLs embedded in
                    // <img> tags, which cannot attach a bearer header.
                    requests.requestMatchers(HttpMethod.GET, "/api/media/**").permitAll();
                    // The WebSocket handshake authenticates with a one-time
                    // ticket in SubjectHandshakeInterceptor; the HTTP fence
                    // cannot see a browser WebSocket Authorization header.
                    requests.requestMatchers("/api/messaging/socket").permitAll();
                    if (canVerifyTokens) {
                        requests.anyRequest().authenticated();
                    } else {
                        requests.anyRequest().denyAll();
                    }
                });

        if (canVerifyTokens) {
            http.exceptionHandling(exceptions -> exceptions
                    .authenticationEntryPoint((request, response, failure) ->
                            writeSecurityError(response, HttpServletResponse.SC_UNAUTHORIZED,
                                    "UNAUTHORIZED", "unauthorized"))
                    .accessDeniedHandler((request, response, failure) ->
                            writeSecurityError(response, HttpServletResponse.SC_FORBIDDEN,
                                    "FORBIDDEN", "forbidden")));
            // The converter is what turns the verified Jwt into a PrincipalContext
            // carrying realm roles. Without it Spring's default converter maps only
            // scopes, so every caller arrives with no authorities.
            http.oauth2ResourceServer(oauth2 -> oauth2.jwt(jwt ->
                    jwt.jwtAuthenticationConverter(new PrincipalAuthenticationConverter())));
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
}
