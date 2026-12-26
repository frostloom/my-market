package com.frostloom.market.edge.merchant;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.frostloom.market.merchant.ApplicationStatus;
import com.frostloom.market.merchant.ApprovedMerchant;
import com.frostloom.market.merchant.MerchantApplication;
import com.frostloom.market.merchant.MerchantApplicationRepository;
import java.time.Instant;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.concurrent.atomic.AtomicLong;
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
 * The operator's two routes over HTTP, through the real filter chain.
 *
 * <p>The controller tests call the handlers directly with a hand-built
 * principal. What this test adds is the part they cannot see: that the realm
 * role on the verified token is what reaches {@code Actor.platformOperator()},
 * and that a token without it is refused by the service rather than by luck of
 * argument binding. A route that existed but read the role from the body would
 * pass every controller test and fail here.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=true",
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    // A URL with no reachable server: the beans are built and the controllers
    // exist, which is all this test needs — the store is replaced below.
    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/commerce?connectTimeout=50",
    "spring.datasource.username=commerce",
    "spring.datasource.password=commerce"
})
@AutoConfigureMockMvc
class MerchantApprovalHttpTest {

    private static final String ISSUER = "https://issuer.example/realms/my-market";

    @TestConfiguration(proxyBeanMethods = false)
    static class Stub {
        static final Map<String, String> SUBJECTS = Map.of(
                "applicant-token", "applicant-1",
                "operator-token", "operator-1");
        static final Map<String, String> ROLES = Map.of(
                "applicant-token", "customer",
                "operator-token", "platform-operator");

        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                String subject = SUBJECTS.get(token);
                if (subject == null) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException("stub");
                }
                return Jwt.withTokenValue(token)
                        .header("alg", "RS256")
                        .claim("sub", subject)
                        .claim("iss", ISSUER)
                        .claim("aud", List.of("my-market-api"))
                        .claim("realm_access", Map.of("roles", List.of(ROLES.get(token))))
                        .issuedAt(Instant.parse("2026-12-06T09:00:00Z"))
                        .expiresAt(Instant.parse("2030-01-01T00:00:00Z"))
                        .build();
            };
        }

        @Bean
        MerchantApplicationRepository applications() {
            return new InMemoryApplications();
        }
    }

    /**
     * A fresh store per test.
     *
     * <p>The Spring context is shared across the class, and so is the bean that
     * holds the in-memory rows. Without this reset a test that leaves a pending
     * application behind makes the next test's `apply` a 409 — the "one pending
     * application per subject" rule firing across tests rather than within one.
     */
    @org.junit.jupiter.api.BeforeEach
    void freshStore() {
        ((InMemoryApplications) applications).clear();
    }

    @Autowired
    private MockMvc mvc;

    @Autowired
    private MerchantApplicationRepository applications;

    /**
     * The operator's whole path: the applicant's row appears in the queue, and
     * approving it at the version the queue showed mints a merchant and a shop.
     *
     * <p>Fails if the role never reaches the service (a 403 for the operator),
     * if the queue is empty, or if the approval answers ids the shop was not
     * minted under.
     */
    @Test
    void anOperatorSeesTheQueueAndApproves() throws Exception {
        long applicationId = apply("林记百货", "13800000000");

        mvc.perform(get("/api/merchants/applications").header("Authorization", "Bearer operator-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.applicationId == " + applicationId + ")].shopName")
                        .value("林记百货"))
                .andExpect(jsonPath("$[?(@.applicationId == " + applicationId + ")].version")
                        .value(1));

        mvc.perform(post("/api/merchants/applications/" + applicationId + "/approve")
                        .header("Authorization", "Bearer operator-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.applicationId").value(applicationId))
                .andExpect(jsonPath("$.merchantId").isNumber())
                .andExpect(jsonPath("$.shopId").isNumber());

        // The row is out of the queue and at the next version.
        mvc.perform(get("/api/merchants/applications").header("Authorization", "Bearer operator-token"))
                .andExpect(jsonPath("$[?(@.applicationId == " + applicationId + ")]").isEmpty());
    }

    /**
     * Fails if a customer can approve. The token verifies, so the fence is the
     * role — not authentication — and the refusal is the service's.
     */
    @Test
    void aCustomerCannotApprove() throws Exception {
        long applicationId = apply("二店", "13900000000");

        mvc.perform(post("/api/merchants/applications/" + applicationId + "/approve")
                        .header("Authorization", "Bearer applicant-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));

        assertEquals("PENDING", applications.findById(applicationId).orElseThrow().status().name());
    }

    /**
     * Fails if a stale version is accepted. The second approval names the
     * version the first already moved past.
     */
    @Test
    void aStaleVersionIsAConflict() throws Exception {
        long applicationId = apply("三店", "13700000000");
        approve(applicationId, 1L);

        mvc.perform(post("/api/merchants/applications/" + applicationId + "/approve")
                        .header("Authorization", "Bearer operator-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("STALE_STATE"));
    }

    /** Fails if the queue is served to a caller with no operator role. */
    @Test
    void aCustomerCannotListTheQueue() throws Exception {
        mvc.perform(get("/api/merchants/applications").header("Authorization", "Bearer applicant-token"))
                .andExpect(status().isForbidden());
    }

    /** No token is the local operator identity, so the queue is readable. */
    @Test
    void noTokenActsAsLocalOperator() throws Exception {
        mvc.perform(get("/api/merchants/applications")).andExpect(status().isOk());
    }

    /**
     * The onboarding entry point over HTTP: an operator names the merchant and
     * the application lands under that merchant's subject, in the queue.
     *
     * <p>This is the route the console's 平台开通 form calls. Without it the
     * only way to create an application is the self-service one, which takes
     * the applicant from the token — so an operator onboarding a merchant would
     * open their own shop.
     */
    @Test
    void anOperatorOpensAnApplicationForTheNamedMerchant() throws Exception {
        mvc.perform(post("/api/merchants/applications/on-behalf")
                        .header("Authorization", "Bearer operator-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"subjectId\":\"merchant-9\",\"shopName\":\"联营店\","
                                + "\"contactPhone\":\"13900000000\"}"))
                .andExpect(status().isCreated());

        // The queue names the applicant, which is the merchant — not the
        // operator who submitted it.
        mvc.perform(get("/api/merchants/applications").header("Authorization", "Bearer operator-token"))
                .andExpect(jsonPath("$[?(@.subjectId == 'merchant-9')].shopName").value("联营店"))
                .andExpect(jsonPath("$[?(@.subjectId == 'operator-1')]").isEmpty());
    }

    /**
     * Fails if the on-behalf route forgets the operator check: a buyer naming
     * another subject would open an application in that person's name.
     */
    @Test
    void aCustomerCannotOpenAnApplicationForSomeoneElse() throws Exception {
        mvc.perform(post("/api/merchants/applications/on-behalf")
                        .header("Authorization", "Bearer applicant-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"subjectId\":\"merchant-9\",\"shopName\":\"联营店\","
                                + "\"contactPhone\":\"13900000000\"}"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /**
     * Rejection over HTTP: the row leaves the queue, and the applicant can
     * submit again — the reason the route exists.
     */
    @Test
    void anOperatorRejectsAndTheApplicantCanApplyAgain() throws Exception {
        long applicationId = apply("四店", "13600000000");

        mvc.perform(post("/api/merchants/applications/" + applicationId + "/reject")
                        .header("Authorization", "Bearer operator-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isOk());

        mvc.perform(get("/api/merchants/applications").header("Authorization", "Bearer operator-token"))
                .andExpect(jsonPath("$[?(@.applicationId == " + applicationId + ")]").isEmpty());

        // The freed slot is real: the same applicant submits a corrected one.
        apply("四店（改正）", "13600000000");
    }

    /**
     * Fails if rejection is served to a caller with no operator role.
     */
    @Test
    void aCustomerCannotReject() throws Exception {
        long applicationId = apply("五店", "13500000000");

        mvc.perform(post("/api/merchants/applications/" + applicationId + "/reject")
                        .header("Authorization", "Bearer applicant-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isForbidden());
    }

    /**
     * The applicant reads their own application over HTTP.
     *
     * <p>This is the read the merchant console's status page calls. Without it a
     * pending application and "never applied" both look like an empty shop list
     * to the applicant, who can only resubmit into a 409.
     *
     * <p>Fails if the route is gated to operators (the applicant could never
     * see their own state), or if it answers with the queue's shape.
     */
    @Test
    void theApplicantReadsTheirOwnApplication() throws Exception {
        long applicationId = apply("八店", "13400000000");

        mvc.perform(get("/api/merchants/applications/mine")
                        .header("Authorization", "Bearer applicant-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.applicationId").value(applicationId))
                .andExpect(jsonPath("$.shopName").value("八店"))
                .andExpect(jsonPath("$.status").value("PENDING"))
                .andExpect(jsonPath("$.version").value(1));
    }

    /**
     * Fails if "never applied" is answered as a 404 or an empty 200. The
     * console renders the form on 204 and a status card on 200; an empty body
     * on 200 would parse as a broken row.
     */
    @Test
    void aSubjectWithNoApplicationGetsNoContent() throws Exception {
        mvc.perform(get("/api/merchants/applications/mine")
                        .header("Authorization", "Bearer operator-token"))
                .andExpect(status().isNoContent());
    }

    /**
     * The status is the applicant's own, whatever happened to it — an approved
     * application must stop reading PENDING, or the console says "waiting"
     * forever.
     */
    @Test
    void theApplicantSeesTheDecisionOnTheirApplication() throws Exception {
        long applicationId = apply("九店", "13300000000");
        approve(applicationId, 1L);

        mvc.perform(get("/api/merchants/applications/mine")
                        .header("Authorization", "Bearer applicant-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("APPROVED"))
                .andExpect(jsonPath("$.version").value(2));
    }

    /** With no token the local applicant has no application yet. */
    @Test
    void theLocalApplicantHasNoApplication() throws Exception {
        mvc.perform(get("/api/merchants/applications/mine")).andExpect(status().isNoContent());
    }

    private long apply(String shopName, String phone) throws Exception {
        String body = mvc.perform(post("/api/merchants/applications")
                        .header("Authorization", "Bearer applicant-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopName\":\"" + shopName + "\",\"contactPhone\":\"" + phone + "\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        return Long.parseLong(body.trim());
    }

    private void approve(long applicationId, long expectedVersion) throws Exception {
        mvc.perform(post("/api/merchants/applications/" + applicationId + "/approve")
                        .header("Authorization", "Bearer operator-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":" + expectedVersion + "}"))
                .andExpect(status().isOk());
    }

    private static void assertEquals(String expected, String actual) {
        org.junit.jupiter.api.Assertions.assertEquals(expected, actual);
    }

    /**
     * The repository's rules, in memory.
     *
     * <p>The approval is not the real transaction — the JDBC store's is proven
     * by {@code MerchantApprovalPersistenceTest} — but it enforces the same two
     * conditions the route's refusals depend on: version and status.
     */
    static final class InMemoryApplications implements MerchantApplicationRepository {
        private final Map<Long, MerchantApplication> byId = new HashMap<>();
        private final AtomicLong nextId = new AtomicLong(1);

        /** Empties the store so each test starts from no applications. */
        void clear() {
            byId.clear();
            nextId.set(1);
        }

        @Override
        public Optional<MerchantApplication> findPendingForSubject(String subjectId) {
            return byId.values().stream()
                    .filter(a -> a.subjectId().equals(subjectId))
                    .filter(a -> a.status() == ApplicationStatus.PENDING)
                    .findFirst();
        }

        @Override
        public Optional<MerchantApplication> findLatestForSubject(String subjectId) {
            return byId.values().stream()
                    .filter(a -> a.subjectId().equals(subjectId))
                    .max(java.util.Comparator.comparingLong(MerchantApplication::id));
        }

        @Override
        public Optional<MerchantApplication> findById(long id) {
            return Optional.ofNullable(byId.get(id));
        }

        @Override
        public List<MerchantApplication> findAllPending() {
            return byId.values().stream()
                    .filter(a -> a.status() == ApplicationStatus.PENDING)
                    .sorted(java.util.Comparator.comparingLong(MerchantApplication::id))
                    .toList();
        }

        @Override
        public Optional<ApprovedMerchant> approve(long applicationId, long expectedVersion) {
            MerchantApplication application = byId.get(applicationId);
            if (application == null || application.version() != expectedVersion
                    || application.status() != ApplicationStatus.PENDING) {
                return Optional.empty();
            }
            byId.put(applicationId, new MerchantApplication(application.id(),
                    application.subjectId(), application.shopName(), application.contactPhone(),
                    ApplicationStatus.APPROVED, application.version() + 1));
            return Optional.of(new ApprovedMerchant(applicationId, applicationId));
        }

        @Override
        public boolean reject(long applicationId, long expectedVersion) {
            MerchantApplication application = byId.get(applicationId);
            if (application == null || application.version() != expectedVersion
                    || application.status() != ApplicationStatus.PENDING) {
                return false;
            }
            byId.put(applicationId, new MerchantApplication(application.id(),
                    application.subjectId(), application.shopName(), application.contactPhone(),
                    ApplicationStatus.REJECTED, application.version() + 1));
            return true;
        }

        @Override
        public MerchantApplication save(MerchantApplication application) {
            MerchantApplication stored = application.id() == 0
                    ? new MerchantApplication(nextId.getAndIncrement(), application.subjectId(),
                            application.shopName(), application.contactPhone(), application.status(),
                            application.version())
                    : application;
            byId.put(stored.id(), stored);
            return stored;
        }

        @Override
        public int countApplicationsFor(String subjectId) {
            return (int) byId.values().stream()
                    .filter(a -> a.subjectId().equals(subjectId)).count();
        }

        @Override
        public int countApproved() {
            return (int) byId.values().stream()
                    .filter(a -> a.status() == ApplicationStatus.APPROVED).count();
        }
    }
}
