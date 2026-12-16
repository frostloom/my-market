package com.frostloom.market.edge;

import java.util.List;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.condition.ConditionalOnExpression;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.security.oauth2.core.DelegatingOAuth2TokenValidator;
import org.springframework.security.oauth2.core.OAuth2TokenValidator;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.jwt.JwtClaimValidator;
import org.springframework.security.oauth2.jwt.JwtValidators;
import org.springframework.security.oauth2.jwt.NimbusJwtDecoder;
import org.springframework.security.oauth2.jwt.JwtDecoder;

/**
 * The edge's token decoder, built to agree with the Go verifier.
 *
 * <p>Spring Boot's resource-server auto-configuration adds a validator from
 * {@code issuer-uri} alone. That accepts any token the realm signs — including
 * one minted for another client — while the Go services require the
 * {@code my-market-api} audience. The customer-facing side must not be the
 * weaker one, so the audience is a required configuration key and a token
 * without it is rejected.
 *
 * <p>The bean exists only when an issuer is configured. Without one there is
 * nothing to verify against, and {@link EdgeSecurityConfiguration} denies every
 * non-probe request rather than admitting unverified callers.
 */
@Configuration(proxyBeanMethods = false)
@ConditionalOnExpression("'${spring.security.oauth2.resourceserver.jwt.issuer-uri:}'.length() > 0")
class EdgeTokenDecoderConfiguration {

    @Bean
    JwtDecoder jwtDecoder(
            @Value("${spring.security.oauth2.resourceserver.jwt.issuer-uri}") String issuer,
            @Value("${spring.security.oauth2.resourceserver.jwt.jwk-set-uri:}") String jwkSetUri,
            @Value("${market.oidc.audience}") String audience) {
        // The browser reaches Keycloak through the public issuer, while
        // containers fetch JWKS from the internal service name. Both validate
        // the same issuer claim and audience.
        NimbusJwtDecoder decoder = jwkSetUri.isBlank()
                ? NimbusJwtDecoder.withIssuerLocation(issuer).build()
                : NimbusJwtDecoder.withJwkSetUri(jwkSetUri).build();

        OAuth2TokenValidator<Jwt> audienceValidator =
                new JwtClaimValidator<List<String>>("aud",
                        aud -> aud != null && aud.contains(audience));
        decoder.setJwtValidator(new DelegatingOAuth2TokenValidator<>(
                JwtValidators.createDefaultWithIssuer(issuer), audienceValidator));
        return decoder;
    }
}
