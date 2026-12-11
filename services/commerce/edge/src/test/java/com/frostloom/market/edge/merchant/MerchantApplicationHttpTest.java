package com.frostloom.market.edge.merchant;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.frostloom.market.merchant.MerchantApplication;
import com.frostloom.market.merchant.MerchantApplicationRepository;
import com.frostloom.market.merchant.MerchantApplicationService;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.context.annotation.Bean;
import org.springframework.http.MediaType;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.jwt.JwtDecoder;
import org.springframework.test.web.servlet.MockMvc;

/**
 * The onboarding endpoint over HTTP, with the principal injected by the shared
 * resolver.
 *
 * <p>The controller's own decision is covered by
 * {@link MerchantApplicationControllerTest}, which calls it directly. What this
 * test adds is the seam that test cannot see: that the security-starter's
 * argument resolver is registered in this context and turns a verified token
 * into the {@code PrincipalContext} the handler declares. Before the resolver
 * moved into the starter, that seam did not exist at all — the handler had a
 * parameter nothing could fill, and the failure would have been a runtime
 * exception on the first real request.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=true",
    // No issuer: the production decoder stays inactive and the stub is the only
    // JwtDecoder, so the chain authenticates and the resolver runs.
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    // A URL with no reachable server: the adapters are built but never connect
    // at startup, and the controller exists — which is what the resolver seam
    // needs to be exercised.
    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/commerce?connectTimeout=50",
    "spring.datasource.username=commerce",
    "spring.datasource.password=commerce"
})
@AutoConfigureMockMvc
class MerchantApplicationHttpTest {

    private static final String SUBJECT = "subject-1";
    private static final String ISSUER = "https://issuer.example/realms/my-market";

    /**
     * A {@code @TestConfiguration}, not a {@code @Configuration}: a nested
     * {@code @Configuration} would become the test's own configuration root and
     * the application class would never be scanned, so no controller would
     * exist. A test configuration is excluded from that detection and is
     * merged into the application's context instead.
     */
    @org.springframework.boot.test.context.TestConfiguration(proxyBeanMethods = false)
    static class Stub {
        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                if (!"test-token".equals(token)) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException("stub");
                }
                return Jwt.withTokenValue(token)
                        .header("alg", "RS256")
                        .claim("sub", SUBJECT)
                        .claim("iss", ISSUER)
                        .claim("aud", List.of("my-market-api"))
                        .claim("realm_access", Map.of("roles", List.of("customer")))
                        .issuedAt(Instant.parse("2026-12-06T09:00:00Z"))
                        .expiresAt(Instant.parse("2030-01-01T00:00:00Z"))
                        .build();
            };
        }

        @Bean
        MerchantApplicationRepository applications() {
            return new MerchantApplicationRepository() {
                @Override
                public Optional<MerchantApplication> findPendingForSubject(String subjectId) {
                    return Optional.empty();
                }

                @Override
                public Optional<MerchantApplication> findLatestForSubject(String subjectId) {
                    return Optional.empty();
                }

                @Override
                public MerchantApplication save(MerchantApplication application) {
                    return application;
                }

                @Override
                public Optional<MerchantApplication> findById(long applicationId) {
                    return Optional.empty();
                }

                @Override
                public java.util.List<MerchantApplication> findAllPending() {
                    return java.util.List.of();
                }

                @Override
                public Optional<com.frostloom.market.merchant.ApprovedMerchant> approve(
                        long applicationId, long expectedVersion) {
                    return Optional.empty();
                }

                @Override
                public boolean reject(long applicationId, long expectedVersion) {
                    return false;
                }

                @Override
                public int countApplicationsFor(String subjectId) {
                    return 0;
                }

                @Override
                public int countApproved() {
                    return 0;
                }
            };
        }
    }

    @Autowired
    private MockMvc mvc;





    /**
     * Fails if the resolver is not registered for this context. The handler
     * would have nothing to bind its {@code PrincipalContext} parameter to, and
     * the request would fail rather than answer.
     */
    @Test
    void anApplicationIsAcceptedForTheVerifiedSubject() throws Exception {
        mvc.perform(post("/api/merchants/applications")
                        .header("Authorization", "Bearer test-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopName\":\"林记百货\",\"contactPhone\":\"13800000000\","
                                + "\"subjectId\":\"forged\"}"))
                .andExpect(status().isCreated());
    }

    /** Fails if the fence opens for a caller with no token. */
    @Test
    void noTokenIsUnauthorized() throws Exception {
        mvc.perform(post("/api/merchants/applications")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopName\":\"x\",\"contactPhone\":\"1\"}"))
                .andExpect(status().isUnauthorized());
    }
}
