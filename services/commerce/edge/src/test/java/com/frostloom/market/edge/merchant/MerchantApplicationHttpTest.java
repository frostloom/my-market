package com.frostloom.market.edge.merchant;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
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
            // The token names its own subject, so two tests in one context do
            // not share one pending application. One subject holds at most one
            // pending application by design, and that rule is not what these
            // tests are about.
            return token -> {
                if (token == null || !token.startsWith("test-token")) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException("stub");
                }
                String subject = token.startsWith("test-token.")
                        ? token.substring("test-token.".length())
                        : SUBJECT;
                return Jwt.withTokenValue(token)
                        .header("alg", "RS256")
                        .claim("sub", subject)
                        .claim("iss", ISSUER)
                        .claim("aud", List.of("my-market-api"))
                        .claim("realm_access", Map.of("roles",
                                subject.startsWith("operator") ? List.of("platform-operator") : List.of("customer")))
                        .issuedAt(Instant.parse("2026-12-06T09:00:00Z"))
                        .expiresAt(Instant.parse("2030-01-01T00:00:00Z"))
                        .build();
            };
        }

        @Bean
        MerchantApplicationRepository applications() {
            // with the stored row, so a stub that dropped the save would make
            // the controller fail on a row it had just created — which is a
            // stub defect, not a controller one.
            java.util.Map<Long, MerchantApplication> rows = new java.util.HashMap<>();
            java.util.concurrent.atomic.AtomicLong nextId = new java.util.concurrent.atomic.AtomicLong(1);
            return new MerchantApplicationRepository() {
                @Override
                public Optional<MerchantApplication> findPendingForSubject(String subjectId) {
                    return rows.values().stream()
                            .filter(row -> row.subjectId().equals(subjectId))
                            .filter(row -> row.status() == com.frostloom.market.merchant.ApplicationStatus.PENDING)
                            .findFirst();
                }

                @Override
                public MerchantApplication save(MerchantApplication application) {
                    MerchantApplication stored = application.id() == 0
                            ? new MerchantApplication(nextId.getAndIncrement(), application.subjectId(),
                                    application.shopName(), application.contactPhone(),
                                    application.status(), application.version())
                            : application;
                    rows.put(stored.id(), stored);
                    return stored;
                }

                @Override
                public Optional<MerchantApplication> findById(long applicationId) {
                    return Optional.ofNullable(rows.get(applicationId));
                }

                @Override
                public int countApplicationsFor(String subjectId) {
                    return (int) rows.values().stream()
                            .filter(row -> row.subjectId().equals(subjectId)).count();
                }

                @Override
                public int countApproved() {
                    return (int) rows.values().stream()
                            .filter(row -> row.status() == com.frostloom.market.merchant.ApplicationStatus.APPROVED)
                            .count();
                }
            };
        }

        /**
         * The membership store approval writes into. It must be a stub here:
         * the real one is JDBC, and this context's datasource points at no
         * server on purpose. Without this bean the approval path would dial
         * a port that is not listening and fail on the connection, not on the
         * rule the test is about.
         */
        @Bean
        com.frostloom.market.merchant.ShopMembershipRepository memberships() {
            java.util.Map<String, com.frostloom.market.account.ShopMembership> rows = new java.util.HashMap<>();
            return new com.frostloom.market.merchant.ShopMembershipRepository() {
                @Override
                public Optional<com.frostloom.market.account.ShopMembership> find(String subjectId, long shopId) {
                    return Optional.ofNullable(rows.get(subjectId + "|" + shopId));
                }

                @Override
                public void grant(com.frostloom.market.account.ShopMembership membership) {
                    rows.put(membership.subjectId() + "|" + membership.shopId(), membership);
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

    /**
     * The response must be the application the client renders.
     *
     * <p>The operations console decodes {@code applicationId}, {@code status}
     * and {@code version} from this response and shows them on screen. A bare id
     * decodes to an object of undefined fields, and the console renders an
     * em dash where the application should be — which is exactly what a real
     * browser showed while this endpoint answered 201. The status must also be
     * the server's, not a client-side guess: the approve button is gated on it.
     */
    @Test
    void theCreatedApplicationIsReturnedInFull() throws Exception {
        mvc.perform(post("/api/merchants/applications")
                        .header("Authorization", "Bearer test-token.full-view")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopName\":\"林记百货\",\"contactPhone\":\"13800000000\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.applicationId").isNumber())
                .andExpect(jsonPath("$.shopName").value("林记百货"))
                .andExpect(jsonPath("$.status").value("PENDING"))
                .andExpect(jsonPath("$.version").value(1));
    }

    /** Fails if the fence opens for a caller with no token. */
    @Test
    void noTokenIsUnauthorized() throws Exception {
        mvc.perform(post("/api/merchants/applications")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopName\":\"x\",\"contactPhone\":\"1\"}"))
                .andExpect(status().isUnauthorized());
    }

    /**
     * The console's approve button calls this route. Without it the button
     * answers 404 and the whole onboarding vertical stops after submission.
     *
     * <p>A customer is not a platform operator, so the refusal must be a 403
     * the client can show — not a 404 from an unmapped route and not a 500.
     */
    @Test
    void approvingRequiresAPlatformOperator() throws Exception {
        mvc.perform(post("/api/merchants/applications/1/approve")
                        .header("Authorization", "Bearer test-token.approver")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /**
     * An operator approves the application it read at its version, and the
     * answer is the merchant and shop the approval minted — which the console
     * needs before it can draft a product.
     *
     * <p>A stale version is a 409, not a second merchant: two reviewers on the
     * same screen must not both win.
     */
    @Test
    void anOperatorApprovesAtTheVersionItRead() throws Exception {
        String applicant = "test-token.operator-applicant";
        String created = mvc.perform(post("/api/merchants/applications")
                        .header("Authorization", "Bearer " + applicant)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopName\":\"林记百货\",\"contactPhone\":\"13800000000\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        long applicationId = new com.fasterxml.jackson.databind.ObjectMapper()
                .readTree(created).get("applicationId").asLong();

        // A reviewer whose screen showed a different version must lose. This
        // is what proves the handler forwards the body's version rather than
        // assuming one: a hardcoded version would approve here and pass.
        mvc.perform(post("/api/merchants/applications/" + applicationId + "/approve")
                        .header("Authorization", "Bearer test-token.operator-reviewer")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":999}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("STALE_STATE"));

        mvc.perform(post("/api/merchants/applications/" + applicationId + "/approve")
                        .header("Authorization", "Bearer test-token.operator-reviewer")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.merchantId").isNumber())
                .andExpect(jsonPath("$.shopId").isNumber());

        mvc.perform(post("/api/merchants/applications/" + applicationId + "/approve")
                        .header("Authorization", "Bearer test-token.operator-reviewer")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("STALE_STATE"));
    }
}
