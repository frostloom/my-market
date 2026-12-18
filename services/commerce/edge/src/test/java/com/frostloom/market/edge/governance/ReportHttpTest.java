package com.frostloom.market.edge.governance;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.governance.EvidenceStore;
import com.frostloom.market.governance.EvidenceStore.EvidenceContent;
import com.frostloom.market.governance.Report;
import com.frostloom.market.governance.ReportRepository;
import com.frostloom.market.governance.ReportService;
import com.frostloom.market.merchant.ShopMembershipRepository;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HashMap;
import java.util.LinkedHashMap;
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
 * The report routes, through the real filter chain.
 *
 * <p>What this adds over the service tests: the reporter is the token's subject
 * (a body field cannot substitute), the operator flag comes from the realm
 * role, and the shop an operator is excluded for is the report's own row — not
 * a shop the caller names. A route that read either from the body would pass
 * every service test and fail here.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=false",
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    // No reachable server: the beans are built and the controllers exist, and
    // the stores below replace the JDBC adapters this test does not exercise.
    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/commerce?connectTimeout=50",
    "spring.datasource.username=commerce",
    "spring.datasource.password=commerce"
})
@AutoConfigureMockMvc
class ReportHttpTest {

    private static final String ISSUER = "https://issuer.example/realms/my-market";
    private static final String REPORTER = "reporter-1";
    private static final String OTHER = "reporter-2";
    private static final String OPERATOR = "operator-1";
    private static final String SHOP_OWNER = "shop-owner-1";
    private static final long SHOP = 12L;

    @TestConfiguration(proxyBeanMethods = false)
    static class Stub {
        static final Map<String, List<String>> TOKENS = Map.of(
                "reporter-token", List.of(REPORTER, "customer"),
                "other-token", List.of(OTHER, "customer"),
                "operator-token", List.of(OPERATOR, "platform-operator"),
                // A platform operator who also owns the reported shop: the role
                // alone must not let them judge a case about their own shop.
                "owner-token", List.of(SHOP_OWNER, "customer", "merchant-user", "platform-operator"),
                // A plain merchant: no platform role, so neither the queue nor
                // a timeline is theirs.
                "merchant-token", List.of(SHOP_OWNER, "customer", "merchant-user"));

        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                List<String> claims = TOKENS.get(token);
                if (claims == null) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException("stub");
                }
                return Jwt.withTokenValue(token)
                        .header("alg", "RS256")
                        .claim("sub", claims.get(0))
                        .claim("iss", ISSUER)
                        .claim("aud", List.of("my-market-api"))
                        .claim("realm_access", Map.of("roles", claims.subList(1, claims.size())))
                        .issuedAt(Instant.parse("2026-12-06T09:00:00Z"))
                        .expiresAt(Instant.parse("2030-01-01T00:00:00Z"))
                        .build();
            };
        }

        /**
         * The test's stores are primary.
         *
         * <p>The production configuration still defines the JDBC adapters — they
         * are what a deployment uses — but they point at a database this test
         * does not run. Marking these primary is how the in-memory ones win
         * without deleting the production wiring from the context.
         */
        @Bean
        @org.springframework.context.annotation.Primary
        ReportRepository reports() {
            return new InMemoryReports();
        }

        @Bean
        @org.springframework.context.annotation.Primary
        EvidenceStore evidence() {
            return new InMemoryEvidence();
        }

        @Bean
        @org.springframework.context.annotation.Primary
        AuditTrail audit() {
            return new InMemoryAudit();
        }

        @Bean
        @org.springframework.context.annotation.Primary
        ShopMembershipRepository memberships() {
            return new InMemoryMemberships();
        }
    }

    @Autowired
    private MockMvc mvc;

    @Autowired
    private ReportRepository reports;

    /**
     * The reporter's whole path: file, the platform claims and rejects, the
     * reporter appeals and reads the timeline, the platform closes.
     *
     * <p>Fails if the reporter is taken from the body, if the queue is empty for
     * the operator, or if any transition's status is not the one the service
     * decided.
     */
    @Test
    void aReportIsFiledAdjudicatedAppealedAndClosed() throws Exception {
        long reportId = file("reporter-token", "REVIEW", 7001L, "辱骂", "report-op-1");

        mvc.perform(get("/api/reports/me").header("Authorization", "Bearer reporter-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.reportId == " + reportId + ")].status")
                        .value("submitted"))
                .andExpect(jsonPath("$[?(@.reportId == " + reportId + ")].evidenceRef")
                        .value("review:7001:v2"));
        mvc.perform(get("/api/reports/me").header("Authorization", "Bearer other-token"))
                .andExpect(jsonPath("$[?(@.reportId == " + reportId + ")]").isEmpty());

        mvc.perform(get("/api/reports/queue").header("Authorization", "Bearer operator-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.reportId == " + reportId + ")].status")
                        .value("submitted"));

        mvc.perform(post("/api/reports/" + reportId + "/claim")
                        .header("Authorization", "Bearer operator-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("in_review"));

        mvc.perform(post("/api/reports/" + reportId + "/reject")
                        .header("Authorization", "Bearer operator-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"detail\":\"证据不足\"}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("rejected"));

        mvc.perform(post("/api/reports/" + reportId + "/appeal")
                        .header("Authorization", "Bearer reporter-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"detail\":\"补充证据\"}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("appealed"));

        mvc.perform(get("/api/reports/" + reportId + "/timeline")
                        .header("Authorization", "Bearer reporter-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[0].action").value("report.submit"))
                .andExpect(jsonPath("$[1].action").value("report.claim"))
                .andExpect(jsonPath("$[2].action").value("report.reject"))
                .andExpect(jsonPath("$[3].action").value("report.appeal"));

        mvc.perform(post("/api/reports/" + reportId + "/close")
                        .header("Authorization", "Bearer operator-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("closed"));

        // A closed case leaves the queue but stays in the reporter's list.
        mvc.perform(get("/api/reports/queue").header("Authorization", "Bearer operator-token"))
                .andExpect(jsonPath("$[?(@.reportId == " + reportId + ")]").isEmpty());
        mvc.perform(get("/api/reports/me").header("Authorization", "Bearer reporter-token"))
                .andExpect(jsonPath("$[?(@.reportId == " + reportId + ")].status").value("closed"));
    }

    /**
     * Fails if the reporter is a body field. The token's subject is what the
     * report records, and the body's is ignored.
     */
    @Test
    void theReporterIsTheVerifiedSubject() throws Exception {
        String body = mvc.perform(post("/api/reports")
                        .header("Authorization", "Bearer reporter-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"targetType\":\"REVIEW\",\"targetId\":7101,\"shopId\":" + SHOP
                                + ",\"reason\":\"广告\",\"contentVersion\":2,"
                                + "\"operationId\":\"report-op-2\",\"subjectId\":\"forged\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        long reportId = new com.fasterxml.jackson.databind.ObjectMapper().readTree(body)
                .get("reportId").asLong();

        org.junit.jupiter.api.Assertions.assertEquals(REPORTER,
                reports.find(reportId).orElseThrow().reporterSubjectId());
    }

    /**
     * Fails if the body's shopId is trusted for operator impartiality. The shop
     * is derived from the reported target; naming shop 0 or another shop must
     * not let the target shop's owner adjudicate.
     */
    @Test
    void theReportedShopComesFromTheTargetNotTheBody() throws Exception {
        String body = mvc.perform(post("/api/reports")
                        .header("Authorization", "Bearer reporter-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"targetType\":\"REVIEW\",\"targetId\":7151,"
                                + "\"shopId\":0,\"reason\":\"辱骂\",\"contentVersion\":2,"
                                + "\"operationId\":\"report-op-shop\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.shopId").value(SHOP))
                .andReturn().getResponse().getContentAsString();
        long reportId = new com.fasterxml.jackson.databind.ObjectMapper().readTree(body)
                .get("reportId").asLong();

        mvc.perform(post("/api/reports/" + reportId + "/claim")
                        .header("Authorization", "Bearer owner-token"))
                .andExpect(status().isForbidden());
    }

    /**
     * Fails if a customer can read the platform queue or adjudicate. The token
     * verifies, so the fence is the role — and the refusal is the service's.
     */
    @Test
    void adjudicationNeedsThePlatformRole() throws Exception {
        long reportId = file("reporter-token", "MESSAGE", 8101L, "骚扰", "report-op-3");

        mvc.perform(get("/api/reports/queue").header("Authorization", "Bearer reporter-token"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));

        mvc.perform(post("/api/reports/" + reportId + "/claim")
                        .header("Authorization", "Bearer reporter-token"))
                .andExpect(status().isForbidden());
        org.junit.jupiter.api.Assertions.assertEquals("submitted",
                reports.find(reportId).orElseThrow().status());
    }

    /**
     * Fails if an operator who owns the reported shop can adjudicate it. The
     * platform role is not enough; the shop membership is what excludes them.
     */
    @Test
    void anOperatorWhoOwnsTheShopCannotJudgeIt() throws Exception {
        long reportId = file("reporter-token", "REVIEW", 7002L, "辱骂", "report-op-4");

        mvc.perform(post("/api/reports/" + reportId + "/claim")
                        .header("Authorization", "Bearer owner-token"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /**
     * Fails if a stranger can appeal someone else's case. An appeal is the
     * reporter's own challenge; the service reads the case's reporter.
     */
    @Test
    void onlyTheReporterAppeals() throws Exception {
        long reportId = file("reporter-token", "REVIEW", 7003L, "辱骂", "report-op-5");
        mvc.perform(post("/api/reports/" + reportId + "/claim")
                        .header("Authorization", "Bearer operator-token"))
                .andExpect(status().isOk());
        mvc.perform(post("/api/reports/" + reportId + "/reject")
                        .header("Authorization", "Bearer operator-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"detail\":\"证据不足\"}"))
                .andExpect(status().isOk());

        mvc.perform(post("/api/reports/" + reportId + "/appeal")
                        .header("Authorization", "Bearer other-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"detail\":\"我替他申诉\"}"))
                .andExpect(status().isForbidden());
    }

    /**
     * Fails if a merchant can read a case's timeline. The trail names actors and
     * decisions; the shop is the subject of the case, not a party to it.
     */
    @Test
    void aMerchantCannotReadTheTimeline() throws Exception {
        long reportId = file("reporter-token", "REVIEW", 7004L, "辱骂", "report-op-6");

        mvc.perform(get("/api/reports/" + reportId + "/timeline")
                        .header("Authorization", "Bearer merchant-token"))
                .andExpect(status().isForbidden());
        mvc.perform(get("/api/reports/" + reportId + "/timeline")
                        .header("Authorization", "Bearer operator-token"))
                .andExpect(status().isOk());
    }

    /**
     * Fails if a report without the client's command key is accepted. The key is
     * the retry's identity; without it a lost response cannot be retried safely.
     */
    @Test
    void aReportWithoutACommandKeyIsRefused() throws Exception {
        mvc.perform(post("/api/reports")
                        .header("Authorization", "Bearer reporter-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"targetType\":\"REVIEW\",\"targetId\":7005,\"shopId\":" + SHOP
                                + ",\"reason\":\"广告\",\"contentVersion\":1}"))
                .andExpect(status().isBadRequest())
                .andExpect(jsonPath("$.error.code").value("BAD_REQUEST"));
    }

    /**
     * Fails if a report naming a version of the content that is not stored is
     * accepted. The adjudicator must judge what was reported, not what the row
     * says now.
     */
    @Test
    void aStaleContentVersionIsRefused() throws Exception {
        mvc.perform(post("/api/reports")
                        .header("Authorization", "Bearer reporter-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"targetType\":\"REVIEW\",\"targetId\":7006,\"shopId\":" + SHOP
                                + ",\"reason\":\"广告\",\"contentVersion\":1,"
                                + "\"operationId\":\"report-op-7\"}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("ILLEGAL_STATE"));
    }

    /** Fails if the fence opens for a caller with no token. */
    @Test
    void noTokenIsUnauthorized() throws Exception {
        mvc.perform(get("/api/reports/me")).andExpect(status().isUnauthorized());
    }

    private long file(String token, String targetType, long targetId, String reason,
            String operationId) throws Exception {
        // A review is at v2 and a message is immutable at v1, which is what the
        // evidence store enforces; the helper names the version each target has.
        long contentVersion = "MESSAGE".equals(targetType) ? 1L : 2L;
        String body = mvc.perform(post("/api/reports")
                        .header("Authorization", "Bearer " + token)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"targetType\":\"" + targetType + "\",\"targetId\":" + targetId
                                + ",\"shopId\":" + SHOP + ",\"reason\":\"" + reason
                                + "\",\"contentVersion\":" + contentVersion
                                + ",\"operationId\":\"" + operationId + "\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        return new com.fasterxml.jackson.databind.ObjectMapper().readTree(body)
                .get("reportId").asLong();
    }

    // ---- fakes ----

    /** Fails if report evidence is open to non-operators or missing for operators. */
    @Test
    void operatorsReadReportEvidenceContent() throws Exception {
        String body = mvc.perform(post("/api/reports").header("Authorization", "Bearer reporter-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"targetType\":\"REVIEW\",\"targetId\":9001,\"shopId\":12,"
                                + "\"reason\":\"不实评价\",\"contentVersion\":2,"
                                + "\"operationId\":\"evidence-test-1\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        long reportId = new com.fasterxml.jackson.databind.ObjectMapper().readTree(body)
                .get("reportId").asLong();

        mvc.perform(get("/api/reports/" + reportId + "/evidence")
                        .header("Authorization", "Bearer reporter-token"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
        mvc.perform(get("/api/reports/" + reportId + "/evidence")
                        .header("Authorization", "Bearer operator-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.targetType").value("REVIEW"))
                .andExpect(jsonPath("$.targetId").value(9001))
                .andExpect(jsonPath("$.content").value("被举报内容 9001"));
    }

    static final class InMemoryReports implements ReportRepository {
        private final Map<Long, Report> rows = new LinkedHashMap<>();
        private final Map<String, Long> commandKeys = new HashMap<>();
        private long next = 1;

        @Override
        public Optional<Long> findByCommandKey(String reporter, String targetType, long targetId,
                String reason, String idemKey) {
            return Optional.ofNullable(commandKeys.get(
                    reporter + "|" + targetType + "|" + targetId + "|" + reason + "|" + idemKey));
        }

        @Override
        public boolean existsOpenFor(String reporter, String targetType, long targetId,
                String reason) {
            return rows.values().stream().anyMatch(r -> r.reporterSubjectId().equals(reporter)
                    && r.targetType().equals(targetType) && r.targetId() == targetId
                    && r.reason().equals(reason) && !"closed".equals(r.status()));
        }

        @Override
        public long insert(Report report) {
            long id = next++;
            Report stored = report.withId(id);
            rows.put(id, stored);
            commandKeys.put(stored.reporterSubjectId() + "|" + stored.targetType() + "|"
                    + stored.targetId() + "|" + stored.reason() + "|" + report.commandKey(), id);
            return id;
        }

        @Override
        public Optional<Report> find(long reportId) {
            return Optional.ofNullable(rows.get(reportId));
        }

        @Override
        public List<Report> findByReporter(String reporterSubjectId) {
            return rows.values().stream()
                    .filter(r -> r.reporterSubjectId().equals(reporterSubjectId))
                    .sorted(Comparator.comparingLong(Report::id).reversed())
                    .toList();
        }

        @Override
        public List<Report> findOpen() {
            return rows.values().stream()
                    .filter(r -> !"closed".equals(r.status()))
                    .sorted(Comparator.comparingLong(Report::id).reversed())
                    .toList();
        }

        @Override
        public boolean move(long reportId, String from, String to) {
            Report current = rows.get(reportId);
            if (current == null || !current.status().equals(from)) {
                return false;
            }
            rows.put(reportId, current.withStatus(to));
            return true;
        }
    }

    /**
     * The version rule the JDBC store enforces, in memory.
     *
     * <p>A review is at v2 here; a report naming any other version is a report
     * about content that is no longer stored, and is refused the same way. The
     * helper files every report at v2, so only the stale-version test sends v1.
     */
    static final class InMemoryEvidence implements EvidenceStore {
        @Override
        public long shopIdFor(String targetType, long targetId) {
            return SHOP;
        }

        @Override
        public String snapshot(String targetType, long targetId, long contentVersion) {
            if ("REVIEW".equals(targetType)) {
                if (contentVersion != 2L) {
                    throw new IllegalStateException("review " + targetId + " is at version 2, not "
                            + contentVersion);
                }
                return "review:" + targetId + ":v" + contentVersion;
            }
            if ("MESSAGE".equals(targetType)) {
                if (contentVersion != 1L) {
                    throw new IllegalStateException("message " + targetId + " is immutable");
                }
                return "message:" + targetId + ":seq7";
            }
            throw new IllegalArgumentException("unknown report target type: " + targetType);
        }

        @Override
        public EvidenceContent content(String targetType, long targetId) {
            return new EvidenceContent(targetType, targetId, "被举报内容 " + targetId,
                    Map.of("version", 1L));
        }
    }

    static final class InMemoryAudit implements AuditTrail {
        private final List<Entry> entries = new ArrayList<>();

        @Override
        public void record(Entry entry) {
            entries.add(entry);
        }

        @Override
        public List<Entry> entriesFor(String objectType, long objectId) {
            return entries.stream()
                    .filter(e -> e.objectType().equals(objectType) && e.objectId() == objectId)
                    .toList();
        }
    }

    /** The shop owner is a member of the reported shop and nobody else is. */
    static final class InMemoryMemberships implements ShopMembershipRepository {
        @Override
        public Optional<ShopMembership> find(String subjectId, long shopId) {
            if (SHOP_OWNER.equals(subjectId) && shopId == SHOP) {
                return Optional.of(new ShopMembership(subjectId, shopId, "OWNER"));
            }
            return Optional.empty();
        }
    }
}
