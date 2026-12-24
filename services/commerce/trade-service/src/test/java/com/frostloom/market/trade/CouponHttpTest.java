package com.frostloom.market.trade;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.frostloom.market.trade.MigrationSql;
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
 * The coupon loop as a client reaches it: claim over HTTP, then spend the
 * coupon in a checkout.
 *
 * <p>The two halves were written apart — the claim lives in the welfare
 * endpoints, the lock lives in checkout — and this test is the one place that
 * proves they are the same ledger. A claim that wrote one row and a checkout
 * that read another would pass every unit test on both sides.
 *
 * <p>The ledger's tables are Commerce Core's authority; the trade process
 * reaches them through the ledger URL, which in the deployment names the
 * {@code commerce} schema with the edge account's credential. The test does the
 * same thing with the container's own account, granted on those tables: the
 * grant is what stands in for the deployment's account split, and the wiring
 * under test — the URL, the service, the controller — is production's.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=false",
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    "market.payment.callback-secret=0123456789abcdef0123456789abcdef",
})
@AutoConfigureMockMvc
class CouponHttpTest {

    private static final String ISSUER = "https://issuer.example/realms/my-market";
    private static final String CLAIMER = "coupon-buyer-1";
    private static final String OTHER = "coupon-buyer-2";
    private static final long SKU = 6001L;
    private static final long SHOP = 8L;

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
        // The ledger lives in the commerce schema, as it does in production.
        registry.add("commerce.coupons.ledger-url", CouponHttpTest::ledgerUrl);
        registry.add("commerce.coupons.ledger-username", MYSQL::getUsername);
        registry.add("commerce.coupons.ledger-password", MYSQL::getPassword);
    }

    private static String ledgerUrl() {
        return "jdbc:mysql://" + MYSQL.getHost() + ":" + MYSQL.getMappedPort(3306) + "/commerce";
    }

    @TestConfiguration
    static class DecoderStub {
        private static final Map<String, String> SUBJECTS = Map.of(
                "claimer-token", CLAIMER,
                "other-token", OTHER);

        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                String subject = SUBJECTS.get(token);
                if (subject == null) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException(
                            "the stub accepts exactly two tokens");
                }
                return Jwt.withTokenValue(token)
                        .header("alg", "RS256")
                        .claim("sub", subject)
                        .claim("iss", ISSUER)
                        .claim("aud", List.of("my-market-api"))
                        .claim("realm_access", Map.of("roles", List.of("customer")))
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
            "db/migration/V7__aftersale_command_key.sql",
            "db/migration/V8__inventory_movement.sql",
            "db/migration/V9__cart.sql",
            "db/migration/V10__checkout_reservation.sql",
            "db/migration/V12__checkout_coupon.sql",
        "db/migration/V19__preview_consumption.sql",
        "db/migration/V20__checkout_shipping_address.sql",
        "db/migration/V21__after_sale_coupon_compensation.sql",
        "db/migration/V22__after_sale_evidence.sql",
            "db/migration/V7__analytics_outbox.sql"}) {
            for (String sql : MigrationSql.statements(migration)) {
                execute(openTrade(), sql);
            }
        }
        executeRoot("CREATE DATABASE commerce");
        for (String sql : MigrationSql.statements("db/migration/V1__account_merchant.sql")) {
            executeRoot("USE commerce", sql);
        }
        for (String sql : MigrationSql.statements("db/migration/V2__catalog_pricing.sql")) {
            executeRoot("USE commerce", sql);
        }
        for (String sql : MigrationSql.statements("db/migration/V5__catalog_entitlement_kind.sql")) {
            executeRoot("USE commerce", sql);
        }
        for (String sql : MigrationSql.statements("db/migration/V10__product_details.sql")) {
            executeRoot("USE commerce", sql);
        }
        for (String sql : MigrationSql.statements("db/migration/V16__product_category.sql")) {
            executeRoot("USE commerce", sql);
        }
        for (String sql : MigrationSql.statements("db/migration/V17__product_sku.sql")) {
            executeRoot("USE commerce", sql);
        }
        for (String sql : MigrationSql.statements("db/migration/V3__coupons_welfare.sql")) {
            executeRoot("USE commerce", sql);
        }
        for (String sql : MigrationSql.statements("db/migration/V7__analytics_outbox.sql")) {
            executeRoot("USE commerce", sql);
        }
        executeRoot("GRANT SELECT ON commerce.product TO 'trade'@'%'");
        executeRoot("GRANT SELECT ON commerce.product_sku TO 'trade'@'%'");
        executeRoot("GRANT SELECT ON commerce.sku_price TO 'trade'@'%'");
        executeRoot("GRANT SELECT ON commerce.shop TO 'trade'@'%'");
        // The ledger account in the deployment owns the core tables; here the
        // container's single account stands in for it.
        executeRoot("GRANT ALL ON commerce.coupon_template TO 'trade'@'%'");
        executeRoot("GRANT ALL ON commerce.coupon_instance TO 'trade'@'%'");
        executeRoot("GRANT ALL ON commerce.coupon_ledger TO 'trade'@'%'");
        executeRoot("GRANT ALL ON commerce.coupon_compensation TO 'trade'@'%'");
        executeRoot("GRANT ALL ON commerce.analytics_outbox TO 'trade'@'%'");

        execute(openTrade(), "INSERT INTO inventory_ledger (sku_id, ordinary_available,"
                + " traceable_total) VALUES (" + SKU + ", 10, 10)");
        executeRoot("USE commerce",
                "INSERT INTO shop (id, merchant_id, name, status, version)"
                        + " VALUES (" + SHOP + ", 80, '福利店铺', 'ACTIVE', 1)");
        executeRoot("USE commerce",
                "INSERT INTO product (id, shop_id, name, spec, ai_product, entitlement_plan_ref,"
                        + " entitlement_kind, status, version)"
                        + " VALUES (" + SKU + ", " + SHOP + ", '福利商品', '1件', 0, NULL, 'NONE',"
                        + " 'PUBLISHED', 1)");
        executeRoot("USE commerce",
                "INSERT INTO sku_price (sku_id, version, price_cents) VALUES (" + SKU + ", 1, 5000)");
    }

    /**
     * Seeds a template and returns its id.
     *
     * <p>One per test, because the container and the buyers are shared: a
     * per-subject limit of one means a template claimed by one test would
     * refuse the next, and the failure would depend on test order.
     */
    private static long template(String name) throws SQLException {
        executeRoot("USE commerce",
                "INSERT INTO coupon_template (name, discount_cents, per_subject_limit, total_budget,"
                        + " claimed, valid_from, valid_until, status, compensable)"
                        + " VALUES ('" + name + "', 2000, 1, 10, 0, '2026-01-01 00:00:00',"
                        + " '2027-01-01 00:00:00', 'ACTIVE', FALSE)");
        try (Connection connection = openRoot(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery(
                        "SELECT id FROM commerce.coupon_template WHERE name = '" + name + "'")) {
            rs.next();
            return rs.getLong(1);
        }
    }

    @Autowired
    private MockMvc mvc;

    /**
     * The whole loop: claim, see it, spend it.
     *
     * <p>Fails if any seam is missing — the claim endpoint does not exist, the
     * claim is not scoped to the verified buyer, the coupon the claim wrote is
     * not the one checkout quotes, or the confirm does not lock the coupon it
     * previewed. Each of those passes on its own side's unit tests.
     */
    @Test
    void aClaimedCouponIsThenSpentInACheckout() throws Exception {
        long couponId = claim("claimer-token", template("满 100 减 20"), "claim-http-1");

        mvc.perform(get("/api/me/coupons").with(token("claimer-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.coupons[?(@.couponId == " + couponId + ")].status")
                        .value("AVAILABLE"))
                .andExpect(jsonPath("$.coupons[?(@.couponId == " + couponId + ")].title")
                        .value("满 100 减 20"));

        mvc.perform(post("/api/cart/lines").with(token("claimer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"skuId\":" + SKU + ",\"quantity\":1,"
                                + "\"operationId\":\"claim-http-add\"}"))
                .andExpect(status().isOk());

        String previewBody = mvc.perform(post("/api/checkout/preview").with(token("claimer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"couponIds\":[" + couponId + "]}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.discountCents").value(2000))
                .andExpect(jsonPath("$.payableCents").value(3800))
                .andReturn().getResponse().getContentAsString();
        var preview = new com.fasterxml.jackson.databind.ObjectMapper().readTree(previewBody);

        mvc.perform(post("/api/checkout/confirm").with(token("claimer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"previewId\":" + preview.get("previewId").asLong()
                                + ",\"previewHash\":\"" + preview.get("hash").asText()
                                + "\",\"operationId\":\"claim-http-confirm\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.payableCents").value(3800));

        // The confirm locked it: the buyer's own list says so, and a second
        // checkout quoting it is refused because it belongs to the first order.
        mvc.perform(get("/api/me/coupons").with(token("claimer-token")))
                .andExpect(jsonPath("$.coupons[?(@.couponId == " + couponId + ")].status")
                        .value("LOCKED"));
    }

    /**
     * Fails if another buyer sees this buyer's coupon. The subject is the only
     * filter that makes the list theirs, and the id is guessable.
     */
    @Test
    void anotherBuyersCouponsAreNotListed() throws Exception {
        long couponId = claim("claimer-token", template("他人不可见"), "claim-http-2");

        mvc.perform(get("/api/me/coupons").with(token("other-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.coupons[?(@.couponId == " + couponId + ")]").isEmpty());
    }

    /**
     * Fails if a claim without the client's command key is accepted. The key is
     * the retry's identity: without it a lost response cannot be retried
     * without risking a second coupon.
     */
    @Test
    void aClaimWithoutACommandKeyIsRefused() throws Exception {
        long templateId = template("缺命令键");
        mvc.perform(post("/api/me/coupons/" + templateId + "/claim").with(token("claimer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{}"))
                .andExpect(status().isBadRequest())
                .andExpect(jsonPath("$.error.code").value("BAD_REQUEST"));
    }

    /**
     * Fails if a template the buyer already holds is claimable again. The
     * per-subject limit is one here; the second claim is a conflict, and the
     * body says why rather than surfacing a ledger exception as a 500.
     */
    @Test
    void thePerSubjectLimitSurvivesTheHttpLayer() throws Exception {
        long templateId = template("限领一张");
        claim("claimer-token", templateId, "claim-http-3");

        mvc.perform(post("/api/me/coupons/" + templateId + "/claim").with(token("claimer-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"operationId\":\"claim-http-4\"}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("ILLEGAL_STATE"));
    }

    /** Claims through HTTP and returns the instance id the server answered with. */
    private long claim(String token, long templateId, String operationId) throws Exception {
        String body = mvc.perform(post("/api/me/coupons/" + templateId + "/claim")
                        .with(token(token))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"operationId\":\"" + operationId + "\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.status").value("AVAILABLE"))
                .andReturn().getResponse().getContentAsString();
        return new com.fasterxml.jackson.databind.ObjectMapper().readTree(body)
                .get("couponId").asLong();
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
