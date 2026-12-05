package com.frostloom.market.edge;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.nimbusds.jose.JOSEException;
import com.nimbusds.jose.JWSAlgorithm;
import com.nimbusds.jose.JWSHeader;
import com.nimbusds.jose.crypto.RSASSASigner;
import com.nimbusds.jose.jwk.RSAKey;
import com.nimbusds.jose.jwk.gen.RSAKeyGenerator;
import com.nimbusds.jwt.JWTClaimsSet;
import com.nimbusds.jwt.SignedJWT;
import java.time.Instant;
import java.util.Date;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.Test;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.jwt.JwtDecoder;
import org.springframework.security.oauth2.jwt.JwtException;
import org.springframework.security.oauth2.jwt.NimbusJwtDecoder;

/**
 * The edge must accept exactly the tokens the Go services accept.
 *
 * <p>The Go verifier requires the realm's issuer <em>and</em> the
 * {@code my-market-api} audience. A Spring resource server configured with only
 * an issuer accepts any token from the realm, including one minted for another
 * client — so the two sides disagree about what "authenticated" means, and the
 * weaker side is the customer-facing one.
 */
class EdgeTokenValidationTest {

    private static final String ISSUER = "http://127.0.0.1:8080/realms/my-market";
    private static final String AUDIENCE = "my-market-api";

    private static final RSAKey KEY;

    static {
        try {
            KEY = new RSAKeyGenerator(2048).keyID("edge-test").generate();
        } catch (JOSEException e) {
            throw new ExceptionInInitializerError(e);
        }
    }

    /** The production configuration, with the test realm's public key. */
    private static JwtDecoder decoder() throws JOSEException {
        NimbusJwtDecoder decoder = NimbusJwtDecoder.withPublicKey(KEY.toRSAPublicKey()).build();
        decoder.setJwtValidator(
                new org.springframework.security.oauth2.core.DelegatingOAuth2TokenValidator<>(
                        org.springframework.security.oauth2.jwt.JwtValidators.createDefaultWithIssuer(ISSUER),
                        new org.springframework.security.oauth2.jwt.JwtClaimValidator<List<String>>(
                                "aud", aud -> aud != null && aud.contains(AUDIENCE))));
        return decoder;
    }

    private static String token(String issuer, List<String> audience) throws JOSEException {
        JWTClaimsSet.Builder claims = new JWTClaimsSet.Builder()
                .issuer(issuer)
                .subject("customer-1")
                .claim("preferred_username", "customer-1")
                .claim("realm_access", Map.of("roles", List.of("customer")))
                .expirationTime(Date.from(Instant.now().plusSeconds(300)))
                .issueTime(new Date());
        if (audience != null) {
            claims.audience(audience);
        }
        SignedJWT jwt = new SignedJWT(
                new JWSHeader.Builder(JWSAlgorithm.RS256).keyID(KEY.getKeyID()).build(),
                claims.build());
        jwt.sign(new RSASSASigner(KEY));
        return jwt.serialize();
    }

    @Test
    void acceptsATokenForThePlatformAudience() throws JOSEException {
        Jwt jwt = decoder().decode(token(ISSUER, List.of(AUDIENCE, "account")));

        assertEquals("customer-1", jwt.getSubject());
    }

    @Test
    void rejectsATokenForAnotherClient() throws JOSEException {
        // A token minted for a different client is still realm-signed, which is
        // exactly why issuer-only validation is not enough.
        try {
            decoder().decode(token(ISSUER, List.of("another-client")));
            throw new AssertionError("a token without the platform audience was accepted");
        } catch (JwtException expected) {
            assertTrue(expected.getMessage().contains("aud"), expected.getMessage());
        }
    }

    @Test
    void rejectsATokenWithoutAudience() throws JOSEException {
        try {
            decoder().decode(token(ISSUER, null));
            throw new AssertionError("a token with no audience was accepted");
        } catch (JwtException expected) {
            assertFalse(expected.getMessage().isBlank());
        }
    }
}
