package com.frostloom.market.trade;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.delete;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.context.annotation.Bean;
import org.springframework.http.MediaType;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.jwt.JwtDecoder;
import org.springframework.test.context.DynamicPropertyRegistry;
import org.springframework.test.context.DynamicPropertySource;
import org.springframework.test.web.servlet.MockMvc;
import org.testcontainers.containers.MySQLContainer;

/**
 * The review loop as a client reaches it.
 *
 * <p>Buyer confirms receipt, writes a review, reads it back; the shop's merchant
 * sees it in the queue; the platform publishes it; a stranger then reads it from
 * the shop's public list. Each hop is a different audience and a different
 * authorization decision, and this is the one test where they meet.
 *
 * <p>The delivered-line fact comes from Trade's own tables (the confirm writes
 * {@code delivery}), the review rows live in the {@code commerce} schema the
 * ledger connection names, and the audit trail is the governance table. A unit
 * test on either side would pass with the two halves disagreeing about which
 * line was delivered.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=false",
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    "market.payment.callback-secret=0123456789abcdef0123456789abcdef",
})
@AutoConfigureMockMvc
class ReviewHttpTest {

    private static final String ISSUER = "https://issuer.example/realms/my-market";
    private static final String BUYER = "review-buyer-1";
    private static final String OTHER = "review-buyer-2";
    private static final String OWNER = "review-owner-1";
    private static final String OPERATOR = "review-operator-1";
    private static final long SHOP = 31L;

    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    static {
        MYSQL.start();
    }

    @DynamicPropertySource
    static void properties(DynamicPropertyRegistry registry) {
        registry.add("spring.datasource.url", MYSQL::getJdbcUrl);
        registry.add("spring.datasource.username", MYSQL::getUsername);
        registry.add("spring.datasource.password", MYSQL::getPassword);
        registry.add("commerce.coupons.ledger-url", ReviewHttpTest::ledgerUrl);
        registry.add("commerce.coupons.ledger-username", MYSQL::getUsername);
        registry.add("commerce.coupons.ledger-password", MYSQL::getPassword);
    }

    private static String ledgerUrl() {
        return "jdbc:mysql://" + MYSQL.getHost() + ":" + MYSQL.getMappedPort(3306) + "/commerce";
    }

    @TestConfiguration
    static class DecoderStub {
        private static final Map<String, List<String>> TOKENS = Map.of(
                "buyer-token", List.of(BUYER, "customer"),
                "other-token", List.of(OTHER, "customer"),
                "owner-token", List.of(OWNER, "customer", "merchant-user"),
                "operator-token", List.of(OPERATOR, "platform-operator"),
                "product-buyer-token", List.of("product-buyer-1", "customer"),
                "product-other-token", List.of("product-other-1", "customer"));

        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                List<String> claims = TOKENS.get(token);
                if (claims == null) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException(
                            "the stub accepts four tokens");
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
    }

    @BeforeAll
    static void migrate() throws Exception {
        for (String migration : new String[] {
            "db/migration/V1__inventory.sql",
            "db/migration/V2__checkout_orders.sql",
            "db/migration/V3__payment_tasks.sql",
            "db/migration/V4__fulfillment.sql",
            "db/migration/V5__aftersale_refund.sql",
            "db/migration/V7__analytics_outbox.sql",
            "db/migration/V13__delivery.sql"}) {
            for (String sql : MigrationSql.statements(migration)) {
                execute(openTrade(), sql);
            }
        }
        // The core schema, in its own database as the deployment has it. The
        // ledger connection names this schema; the trade account holds no grant
        // on these tables in production, so the test grants it explicitly.
        executeRoot("CREATE DATABASE commerce");
        for (String migration : new String[] {
            "db/migration/V1__account_merchant.sql",
            "db/migration/V4__review_messaging_governance.sql",
            "db/migration/V12__review_images.sql",
            "db/migration/V18__review_social_and_customer_activity.sql"}) {
            for (String sql : MigrationSql.statements(migration)) {
                executeRoot("USE commerce", sql);
            }
        }
        executeRoot("GRANT SELECT, INSERT, UPDATE ON commerce.review TO 'trade'@'%'");
        for (String table : new String[] {"review_product", "comment_vote", "review_reply",
                "customer_follow", "customer_footprint"}) {
            executeRoot("GRANT SELECT, INSERT, UPDATE, DELETE ON commerce." + table
                    + " TO 'trade'@'%'");
        }
        executeRoot("CREATE TABLE commerce.customer_profile (subject_id VARCHAR(64) PRIMARY KEY,"
                + " display_name VARCHAR(128) NOT NULL DEFAULT '',"
                + " avatar_url VARCHAR(512) NOT NULL DEFAULT '')");
        executeRoot("GRANT SELECT ON commerce.customer_profile TO 'trade'@'%'");
        for (String sql : MigrationSql.statements("db/migration/V7__analytics_outbox.sql")) {
            executeRoot("USE commerce", sql);
        }
        executeRoot("GRANT SELECT, INSERT ON commerce.governance_audit TO 'trade'@'%'");
        executeRoot("GRANT SELECT, INSERT ON commerce.analytics_outbox TO 'trade'@'%'");
        executeRoot("GRANT SELECT ON commerce.shop_membership TO 'trade'@'%'");
        executeRoot("INSERT INTO commerce.shop_membership (subject_id, shop_id, role)"
                + " VALUES ('" + OWNER + "', " + SHOP + ", 'OWNER')");
    }

    @Autowired
    private MockMvc mvc;

    /**
     * The whole loop.
     *
     * <p>Fails if the confirm does not produce the delivered fact a review
     * needs, if the review is not scoped to the buyer who wrote it, if the
     * merchant queue leaks another shop's rows, or if publishing does not make
     * the review visible to a stranger. Each hop passes its own unit test.
     */
    @Test
    void aBuyerConfirmsReviewsAndThePlatformPublishes() throws Exception {
        long orderId = paidOrder("review-flow-1", "SHIPPED");
        long lineId = line(orderId, 1);

        mvc.perform(post("/api/orders/" + orderId + "/lines/" + lineId + "/delivery")
                        .with(token("buyer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"operationId\":\"confirm-http-1\"}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("DELIVERED"));

        String body = mvc.perform(post("/api/orders/" + orderId + "/lines/" + lineId + "/reviews")
                        .with(token("buyer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"rating\":5,\"text\":\"发货很快\",\"operationId\":\"review-http-1\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.rating").value(5))
                .andExpect(jsonPath("$.verifiedPurchase").value(true))
                .andExpect(jsonPath("$.status").value("PENDING_MODERATION"))
                .andExpect(jsonPath("$.createdAt").isString())
                .andExpect(jsonPath("$.subjectId").doesNotExist())
                .andReturn().getResponse().getContentAsString();
        long reviewId = new com.fasterxml.jackson.databind.ObjectMapper().readTree(body)
                .get("reviewId").asLong();

        mvc.perform(get("/api/me/reviews").with(token("buyer-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.reviewId == " + reviewId + ")].text")
                        .value("发货很快"));
        mvc.perform(get("/api/me/reviews").with(token("other-token")))
                .andExpect(jsonPath("$[?(@.reviewId == " + reviewId + ")]").isEmpty());

        // Pending, so a stranger does not see it yet.
        mvc.perform(get("/api/shops/" + SHOP + "/reviews").with(token("other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.reviewId == " + reviewId + ")]").isEmpty());

        // The merchant sees it in the queue, because it is their shop.
        mvc.perform(get("/api/shops/" + SHOP + "/reviews/queue").with(token("owner-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.reviewId == " + reviewId + ")].status")
                        .value("PENDING_MODERATION"));
        // A buyer who is not a member of that shop does not.
        mvc.perform(get("/api/shops/" + SHOP + "/reviews/queue").with(token("other-token")))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));

        mvc.perform(post("/api/reviews/" + reviewId + "/moderation").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"action\":\"PUBLISH\",\"expectedVersion\":1}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("PUBLISHED"));

        mvc.perform(get("/api/shops/" + SHOP + "/reviews").with(token("other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.reviewId == " + reviewId + ")].rating").value(5));
    }

    /**
     * Fails if a review can be written for a line the buyer never received. The
     * entitlement is the confirm, and without it the line is only shipped.
     */
    @Test
    void anUndeliveredLineCannotBeReviewed() throws Exception {
        long orderId = paidOrder("review-flow-2", "SHIPPED");
        long lineId = line(orderId, 1);

        mvc.perform(post("/api/orders/" + orderId + "/lines/" + lineId + "/reviews")
                        .with(token("buyer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"rating\":4,\"text\":\"还没到就评\",\"operationId\":\"review-http-2\"}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("ILLEGAL_STATE"));
    }

    /**
     * Fails if the delivery confirm is not scoped to the buyer. Another token
     * on the same order is a refusal, not a confirmation.
     */
    @Test
    void anotherBuyerCannotConfirmTheDelivery() throws Exception {
        long orderId = paidOrder("review-flow-3", "SHIPPED");
        long lineId = line(orderId, 1);

        mvc.perform(post("/api/orders/" + orderId + "/lines/" + lineId + "/delivery")
                        .with(token("other-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"operationId\":\"confirm-http-3\"}"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /**
     * Fails if a retried submit writes a second review. The operation id is the
     * command key, and a reload must not produce a second opinion on one line.
     */
    @Test
    void aRetriedSubmitReturnsTheSameReview() throws Exception {
        long orderId = paidOrder("review-flow-4", "DELIVERED");
        long lineId = line(orderId, 1);

        String first = mvc.perform(post("/api/orders/" + orderId + "/lines/" + lineId + "/reviews")
                        .with(token("buyer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"rating\":5,\"text\":\"重试\",\"operationId\":\"review-http-4\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        String replay = mvc.perform(post("/api/orders/" + orderId + "/lines/" + lineId + "/reviews")
                        .with(token("buyer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"rating\":5,\"text\":\"重试\",\"operationId\":\"review-http-4\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();

        var mapper = new com.fasterxml.jackson.databind.ObjectMapper();
        org.junit.jupiter.api.Assertions.assertEquals(
                mapper.readTree(first).get("reviewId").asLong(),
                mapper.readTree(replay).get("reviewId").asLong());
    }

    /**
     * Fails if a merchant can moderate through the public route. A shop that
     * could publish or hide its own reviews would make every rating worthless.
     */
    @Test
    void aMerchantCannotModerate() throws Exception {
        long reviewId = submitted("review-flow-5", "review-http-5");

        mvc.perform(post("/api/reviews/" + reviewId + "/moderation").with(token("owner-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"action\":\"PUBLISH\",\"expectedVersion\":1}"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /**
     * Fails if the platform queue needs a shop id to be read, or if it is
     * readable by a merchant. An operator belongs to no shop, so a queue keyed
     * by one would be unreachable for the only role that may moderate.
     */
    @Test
    void thePlatformQueueListsPendingAcrossShops() throws Exception {
        long reviewId = submitted("review-flow-11", "review-http-11");

        mvc.perform(get("/api/reviews/queue").with(token("owner-token")))
                .andExpect(status().isForbidden());

        mvc.perform(get("/api/reviews/queue").with(token("operator-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.reviewId == " + reviewId + ")].status")
                        .value("PENDING_MODERATION"));

        publish(reviewId);

        mvc.perform(get("/api/reviews/queue").with(token("operator-token")))
                .andExpect(jsonPath("$[?(@.reviewId == " + reviewId + ")]").isEmpty());
    }

    /**
     * Fails if a stale moderation overwrites a newer state. The version the
     * moderator read is part of the command.
     */
    @Test
    void aStaleModerationVersionIsAConflict() throws Exception {
        long reviewId = submitted("review-flow-6", "review-http-6");

        mvc.perform(post("/api/reviews/" + reviewId + "/moderation").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"action\":\"PUBLISH\",\"expectedVersion\":1}"))
                .andExpect(status().isOk());

        mvc.perform(post("/api/reviews/" + reviewId + "/moderation").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"action\":\"HIDE\",\"reason\":\"过期\",\"expectedVersion\":1}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("CONFLICT"));
    }

    /**
     * Fails if the shop's reply rewrites the buyer's text. The reply is its own
     * field, and the merchant is the shop's owner.
     */
    @Test
    void theMerchantRepliesWithoutChangingTheText() throws Exception {
        long reviewId = submitted("review-flow-7", "review-http-7");
        publish(reviewId);

        mvc.perform(post("/api/reviews/" + reviewId + "/reply").with(token("owner-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"reply\":\"感谢支持\",\"expectedVersion\":2}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.merchantReply").value("感谢支持"))
                .andExpect(jsonPath("$.text").value("好"));
    }

    /**
     * Fails if the author cannot withdraw. The row is removed, and the public
     * list stops showing it.
     */
    @Test
    void theAuthorWithdrawsTheirReview() throws Exception {
        long reviewId = submitted("review-flow-8", "review-http-8");
        publish(reviewId);

        mvc.perform(delete("/api/reviews/" + reviewId).with(token("buyer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":2}"))
                .andExpect(status().isNoContent());

        mvc.perform(get("/api/shops/" + SHOP + "/reviews").with(token("other-token")))
                .andExpect(jsonPath("$[?(@.reviewId == " + reviewId + ")]").isEmpty());
    }

    /**
     * Fails if a stranger can delete another buyer's review. The route takes no
     * owner from the body; the author is the review's own row.
     */
    @Test
    void aStrangerCannotWithdrawSomeonesReview() throws Exception {
        long reviewId = submitted("review-flow-9", "review-http-9");

        mvc.perform(delete("/api/reviews/" + reviewId).with(token("other-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /**
     * Fails if an unknown moderation action is treated as anything but a bad
     * request. A route that defaulted to publish would turn a typo into one.
     */
    @Test
    void anUnknownModerationActionIsRefused() throws Exception {
        long reviewId = submitted("review-flow-10", "review-http-10");

        mvc.perform(post("/api/reviews/" + reviewId + "/moderation").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"action\":\"APPROVE\",\"expectedVersion\":1}"))
                .andExpect(status().isBadRequest())
                .andExpect(jsonPath("$.error.code").value("BAD_REQUEST"));
    }

    /**
     * A verified buyer reviews a product from its detail page; the review is
     * published, visible to other shoppers, and supports votes and threaded
     * replies. Follows and footprints are scoped to the verified subject.
     */
    @Test
    void aProductReviewSupportsVotesRepliesFollowsAndFootprints() throws Exception {
        long orderId = paidOrderFor("product-buyer-1", "product-review-flow", "DELIVERED");
        line(orderId, 1);

        mvc.perform(post("/api/catalog/products/1/reviews")
                        .with(token("product-other-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"rating\":5,\"text\":\"没买过\",\"operationId\":\"pr-other\"}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("ILLEGAL_STATE"));

        String created = mvc.perform(post("/api/catalog/products/1/reviews")
                        .with(token("product-buyer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"rating\":5,\"text\":\"很好用\",\"operationId\":\"pr-1\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.productId").value(1))
                .andExpect(jsonPath("$.verifiedPurchase").value(true))
                .andExpect(jsonPath("$.status").value("PUBLISHED"))
                .andExpect(jsonPath("$.authorName").isString())
                .andReturn().getResponse().getContentAsString();
        long reviewId = new com.fasterxml.jackson.databind.ObjectMapper().readTree(created)
                .get("id").asLong();

        // Replay returns the same product review rather than writing a second.
        String replay = mvc.perform(post("/api/catalog/products/1/reviews")
                        .with(token("product-buyer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"rating\":4,\"text\":\"重复\",\"operationId\":\"pr-2\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        org.junit.jupiter.api.Assertions.assertEquals(reviewId,
                new com.fasterxml.jackson.databind.ObjectMapper().readTree(replay).get("id").asLong());

        mvc.perform(get("/api/catalog/products/1/reviews").with(token("product-other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.list[?(@.id == " + reviewId + ")].content")
                        .value("很好用"))
                .andExpect(jsonPath("$.list[?(@.id == " + reviewId + ")].authorId")
                        .value("product-buyer-1"));

        mvc.perform(post("/api/reviews/" + reviewId + "/like").with(token("product-other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.likeCount").value(1))
                .andExpect(jsonPath("$.userVote").value("like"));
        mvc.perform(post("/api/reviews/" + reviewId + "/dislike")
                        .with(token("product-other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.likeCount").value(0))
                .andExpect(jsonPath("$.dislikeCount").value(1));

        String replyBody = mvc.perform(post("/api/reviews/" + reviewId + "/replies")
                        .with(token("product-other-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"content\":\"请问耐用吗\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.content").value("请问耐用吗"))
                .andReturn().getResponse().getContentAsString();
        long replyId = new com.fasterxml.jackson.databind.ObjectMapper().readTree(replyBody)
                .get("id").asLong();

        mvc.perform(post("/api/reviews/" + reviewId + "/replies")
                        .with(token("product-buyer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"content\":\"很耐用\",\"parentReplyId\":" + replyId + "}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.replyToId").value("product-other-1"));

        mvc.perform(get("/api/catalog/products/1/reviews").with(token("product-buyer-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.list[?(@.id == " + reviewId + ")].replies.length()")
                        .value(2));

        mvc.perform(delete("/api/reviews/replies/" + replyId)
                        .with(token("product-buyer-token")))
                .andExpect(status().isForbidden());
        mvc.perform(delete("/api/reviews/replies/" + replyId)
                        .with(token("product-other-token")))
                .andExpect(status().isNoContent());

        mvc.perform(post("/api/me/follows/product-buyer-1")
                        .with(token("product-other-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"displayName\":\"买家\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.subjectId").value("product-buyer-1"));
        mvc.perform(get("/api/me/follows/product-buyer-1/status")
                        .with(token("product-other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.following").value(true));
        mvc.perform(get("/api/me/follows").with(token("product-other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.subjectId == 'product-buyer-1')].displayName")
                        .value("买家"));
        mvc.perform(get("/api/me/follow-stats").with(token("product-buyer-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.followers").value(1));

        mvc.perform(post("/api/me/footprints/1").with(token("product-other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.viewCount").value(1));
        mvc.perform(post("/api/me/footprints/1").with(token("product-other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.viewCount").value(2));
        mvc.perform(get("/api/me/footprints").with(token("product-other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.productId == 1)].viewCount").value(2));
        mvc.perform(delete("/api/me/footprints").with(token("product-other-token")))
                .andExpect(status().isNoContent());
        mvc.perform(get("/api/me/footprints").with(token("product-other-token")))
                .andExpect(jsonPath("$").isEmpty());
    }

    // ---- helpers ----

    /** Submits a review for a fresh delivered line and returns its id. */
    private long submitted(String tag, String operationId) throws Exception {
        long orderId = paidOrder(tag, "DELIVERED");
        long lineId = line(orderId, 1);
        String body = mvc.perform(post("/api/orders/" + orderId + "/lines/" + lineId + "/reviews")
                        .with(token("buyer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"rating\":5,\"text\":\"好\",\"operationId\":\"" + operationId + "\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        return new com.fasterxml.jackson.databind.ObjectMapper().readTree(body).get("reviewId").asLong();
    }

    private void publish(long reviewId) throws Exception {
        mvc.perform(post("/api/reviews/" + reviewId + "/moderation").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"action\":\"PUBLISH\",\"expectedVersion\":1}"))
                .andExpect(status().isOk());
    }

    /** A paid checkout with one fulfilment task already in the given state. */
    private static long paidOrder(String tag, String taskState) throws SQLException {
        return paidOrderFor(BUYER, tag, taskState);
    }

    private static long paidOrderFor(String subject, String tag, String taskState)
            throws SQLException {
        try (Connection connection = openTrade(); Statement statement = connection.createStatement()) {
            statement.execute("INSERT INTO checkout (subject_id, idem_key, payable_cents,"
                    + " shipping_method, shipping_fee_cents, status, quote_version)"
                    + " VALUES ('" + subject + "', 'idem-" + tag + "', 2500, 'flat', 0, 'PAID', 1)",
                    Statement.RETURN_GENERATED_KEYS);
            try (var keys = statement.getGeneratedKeys()) {
                keys.next();
                long orderId = keys.getLong(1);
                statement.execute("INSERT INTO fulfillment_group (checkout_id, kind)"
                        + " VALUES (" + orderId + ", 'PHYSICAL')");
                try (var groups = statement.executeQuery(
                        "SELECT MAX(id) FROM fulfillment_group WHERE checkout_id = " + orderId)) {
                    groups.next();
                    statement.execute("INSERT INTO fulfillment_task"
                            + " (group_id, order_id, line_id, kind, quantity, amount_cents, plan_id,"
                            + " tenant_id, state, attempts, version)"
                            + " VALUES (" + groups.getLong(1) + ", " + orderId + ", 0, 'PHYSICAL',"
                            + " 1, 0, 0, 0, '" + taskState + "', 0, 0)");
                }
                return orderId;
            }
        }
    }

    /** Adds a line to the order and points its task at it. */
    private static long line(long orderId, int quantity) throws SQLException {
        try (Connection connection = openTrade(); Statement statement = connection.createStatement()) {
            statement.execute("INSERT INTO order_line (checkout_id, merchant_order_id, sku_id,"
                    + " product_id, shop_id, quantity, unit_price_cents, allocated_cents)"
                    + " VALUES (" + orderId + ", 0, 1, 1, " + SHOP + ", " + quantity
                    + ", 2500, 2500)", Statement.RETURN_GENERATED_KEYS);
            try (var keys = statement.getGeneratedKeys()) {
                keys.next();
                long lineId = keys.getLong(1);
                statement.execute("UPDATE fulfillment_task SET line_id = " + lineId
                        + " WHERE order_id = " + orderId);
                return lineId;
            }
        }
    }

    private static org.springframework.test.web.servlet.request.RequestPostProcessor token(
            String token) {
        return request -> {
            request.addHeader("Authorization", "Bearer " + token);
            return request;
        };
    }

    private static void execute(Connection connection, String sql) throws SQLException {
        try (Statement statement = connection.createStatement()) {
            statement.execute(sql);
        }
    }

    private static void executeRoot(String... statements) throws SQLException {
        try (Connection connection = openRoot(); Statement statement = connection.createStatement()) {
            for (String sql : statements) {
                statement.execute(sql);
            }
        }
    }

    private static Connection openTrade() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    private static Connection openRoot() throws SQLException {
        String url = "jdbc:mysql://" + MYSQL.getHost() + ":" + MYSQL.getMappedPort(3306) + "/";
        return DriverManager.getConnection(url, "root", MYSQL.getPassword());
    }
}
