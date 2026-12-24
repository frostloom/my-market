package com.frostloom.market.trade;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.frostloom.market.security.PrincipalContext;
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
 * The shopping API as a client reaches it: HTTP in, MySQL out.
 *
 * <p>Everything below the servlet is production — the filter chain, the
 * argument resolver, the controllers, the JDBC adapters, the transaction
 * boundaries — and everything above it is the wire. Only the token decoder is
 * replaced, because the realm deliberately ships no user and minting one is a
 * credential the repository must not hold; the decoder's own validation is
 * covered by {@link TradeSecurityTest} and the starter's tests.
 *
 * <p>The test therefore pins what no unit test can: that the pieces are wired
 * to each other. A controller with the right unit test and no bean, a
 * repository the context never builds, or a principal that never reaches the
 * handler all fail here.
 *
 * <p>The catalog tables live in a second schema, as they do in production, and
 * the trade account is granted a read-only view of them. The test seeds through
 * the administrator, which is how an operator's migration would.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=false",
    // The issuer stays unset so the production decoder configuration is
    // inactive and the stub below is the only JwtDecoder. With one present,
    // the filter chain authenticates; that is the branch this test needs.
    "market.oidc.audience=my-market-api",
    // The readiness check names a broker this test does not run; it is not
    // what the test is about.
    "commerce.health.required-config-keys=spring.datasource.url",
    // The callback's HMAC secret, shared with the test's own signing helper.
    "market.payment.callback-secret=0123456789abcdef0123456789abcdef",
})
@AutoConfigureMockMvc
class TradeHttpFlowTest {

    private static final String ISSUER = "https://issuer.example/realms/my-market";
    private static final String BUYER = "http-buyer-1";
    private static final String PAYER = "http-buyer-3";
    private static final String REPLAYER = "http-buyer-5";
    private static final String CLOSED = "http-buyer-4";
    private static final String OTHER = "http-buyer-2";

    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    static {
        MYSQL.start();
    }

    @DynamicPropertySource
    static void datasource(DynamicPropertyRegistry registry) {
        registry.add("spring.datasource.url", MYSQL::getJdbcUrl);
        registry.add("spring.datasource.username", MYSQL::getUsername);
        registry.add("spring.datasource.password", MYSQL::getPassword);
    }

    /**
     * Accepts one fixed token per buyer, and rejects anything else.
     *
     * <p>Several buyers, not one: the ownership check needs a caller who is not
     * the order's owner, and the payment and close tests each need a cart that
     * no earlier test has already put units into. A cart is scoped by subject,
     * so a buyer per test is the isolation — a shared buyer would accumulate
     * every test's lines and make the payable amount depend on test order.
     */
    @TestConfiguration
    static class DecoderStub {
        private static final Map<String, String> SUBJECTS = Map.of(
                "test-token", BUYER,
                "other-token", OTHER,
                "payer-token", PAYER,
                "replayer-token", REPLAYER,
                "closed-token", CLOSED);

        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                String subject = SUBJECTS.get(token);
                if (subject == null) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException(
                            "the stub accepts exactly five tokens");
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
                try (Connection connection = open(); Statement statement = connection.createStatement()) {
                    statement.execute(sql);
                }
            }
        }
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("CREATE DATABASE commerce");
        }
        for (String sql : MigrationSql.statements("db/migration/V1__account_merchant.sql")) {
            try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
                statement.execute("USE commerce");
                statement.execute(sql);
            }
        }
        for (String sql : MigrationSql.statements("db/migration/V2__catalog_pricing.sql")) {
            try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
                statement.execute("USE commerce");
                statement.execute(sql);
            }
        }
        for (String sql : MigrationSql.statements("db/migration/V5__catalog_entitlement_kind.sql")) {
            try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
                statement.execute("USE commerce");
                statement.execute(sql);
            }
        }
        for (String sql : MigrationSql.statements("db/migration/V10__product_details.sql")) {
            try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
                statement.execute("USE commerce");
                statement.execute(sql);
            }
        }
        for (String migration : new String[] {
                "db/migration/V16__product_category.sql",
                "db/migration/V17__product_sku.sql"}) {
            for (String sql : MigrationSql.statements(migration)) {
                try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
                    statement.execute("USE commerce");
                    statement.execute(sql);
                }
            }
        }
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("GRANT SELECT ON commerce.product TO 'trade'@'%'");
            statement.execute("GRANT SELECT ON commerce.product_sku TO 'trade'@'%'");
            statement.execute("GRANT SELECT ON commerce.sku_price TO 'trade'@'%'");
            statement.execute("GRANT SELECT ON commerce.shop TO 'trade'@'%'");
            // Stock the SKU through the trade account's own ledger, so the
            // reservation has something to take.
            statement.execute("USE trade");
            statement.execute("INSERT INTO inventory_ledger (sku_id, ordinary_available,"
                    + " traceable_total) VALUES (5001, 10, 10)");
        }
        // A published product with a price, in the catalog's own schema.
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("USE commerce");
            statement.execute("INSERT INTO shop (id, merchant_id, name, status, version)"
                    + " VALUES (7, 70, '端到端店铺', 'ACTIVE', 1)");
            statement.execute("INSERT INTO product (id, shop_id, name, spec, ai_product,"
                    + " entitlement_plan_ref, entitlement_kind, status, version)"
                    + " VALUES (5001, 7, '端到端商品', '500ml', 0, NULL, 'NONE', 'PUBLISHED', 1)");
            statement.execute("INSERT INTO sku_price (sku_id, version, price_cents)"
                    + " VALUES (5001, 1, 1990)");
            // A draft with a price: priced, but not an offer. The catalogue
            // must not list it and the preview must refuse it.
            statement.execute("INSERT INTO product (id, shop_id, name, spec, ai_product,"
                    + " entitlement_plan_ref, entitlement_kind, status, version)"
                    + " VALUES (5002, 7, '草稿商品', '1L', 0, NULL, 'NONE', 'DRAFT', 1)");
            statement.execute("INSERT INTO sku_price (sku_id, version, price_cents)"
                    + " VALUES (5002, 1, 990)");
            // A published AI credit product with two price versions; the
            // catalogue reads the newest version and the entitlement fields.
            statement.execute("INSERT INTO product (id, shop_id, name, spec, ai_product,"
                    + " entitlement_plan_ref, entitlement_kind, status, version)"
                    + " VALUES (5003, 7, 'AI 积分包', '1000 积分', 1,"
                    + " 'plan-credit-1000', 'CREDIT', 'PUBLISHED', 1)");
            statement.execute("INSERT INTO sku_price (sku_id, version, price_cents)"
                    + " VALUES (5003, 1, 900)");
            statement.execute("INSERT INTO sku_price (sku_id, version, price_cents)"
                    + " VALUES (5003, 2, 990)");
        }
    }

    @Autowired
    private MockMvc mvc;

    /**
     * The whole buyer path over HTTP.
     *
     * <p>Fails if any seam between the controllers, the services and the
     * adapters is missing: a cart line that never reaches MySQL, a preview that
     * cannot read the catalog, a checkout whose aggregate does not commit, or
     * an order read that does not find it.
     */
    @Test
    void aBuyerWalksCartToOrder() throws Exception {
        mvc.perform(post("/api/cart/lines").with(token())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"skuId\":5001,\"productId\":5001,\"shopId\":7,"
                                + "\"quantity\":2,\"operationId\":\"http-add-1\"}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.lines[0].quantity").value(2))
                .andExpect(jsonPath("$.lines[0].unitPriceCents").value(1990))
                .andExpect(jsonPath("$.lines[0].productName").value("端到端商品"))
                .andExpect(jsonPath("$.shippingCents").value(800))
                .andExpect(jsonPath("$.payableCents").value(4780));

        mvc.perform(post("/api/checkout").with(token())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"cartId\":\"cart-1\",\"operationId\":\"http-confirm-1\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.payableCents").value(4780))
                .andExpect(jsonPath("$.status").value("PENDING_PAYMENT"))
                .andExpect(jsonPath("$.quoteVersion").isNumber());

        // The order is read back as its owner sees it. The line names what was
        // bought: "SKU 5001" is not something a buyer can read.
        long orderId = orderIdOfLastCheckout();
        mvc.perform(get("/api/orders/" + orderId).with(token()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.orderId").value(orderId))
                .andExpect(jsonPath("$.lines[0].allocatedCents").value(4780))
                .andExpect(jsonPath("$.lines[0].productName").value("端到端商品"));

        mvc.perform(get("/api/orders").with(token()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[0].orderId").value(orderId))
                .andExpect(jsonPath("$[0].lines[0].productName").value("端到端商品"));
    }

    /**
     * The buyer path through payment and after-sale, over HTTP.
     *
     * <p>Fails if any seam past the order is missing: opening the payment
     * against the buyer's own checkout, the provider's signed callback settling
     * it, the stock hold becoming a sale, or the after-sale request finding the
     * budget the confirm wrote. Each of those was a defect this suite did not
     * catch while it stopped at the order read.
     */
    @Test
    void aBuyerPaysAndAsksForAnAfterSale() throws Exception {
        mvc.perform(post("/api/cart/lines").with(payerToken())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"skuId\":5001,\"productId\":5001,\"shopId\":7,"
                                + "\"quantity\":1,\"operationId\":\"http-add-3\"}"))
                .andExpect(status().isOk());
        String confirmed = mvc.perform(post("/api/checkout").with(payerToken())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"operationId\":\"http-confirm-3\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.payableCents").value(2790))
                .andReturn().getResponse().getContentAsString();
        var confirmedJson = new com.fasterxml.jackson.databind.ObjectMapper().readTree(confirmed);
        long orderId = confirmedJson.get("orderId").asLong();
        long quoteVersion = confirmedJson.get("quoteVersion").asLong();

        // The buyer opens the payment for their own checkout, at the quote the
        // confirm returned: the version is the checkout's own, not the cart's.
        String beginBody = mvc.perform(post("/api/payments/checkouts/" + orderId + "/begin")
                        .with(payerToken())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"amountCents\":2790,\"quoteVersion\":" + quoteVersion + ","
                                + "\"operationId\":\"http-pay-1\"}"))
                .andExpect(status().isOk())
                .andReturn().getResponse().getContentAsString();
        long tradeId = new com.fasterxml.jackson.databind.ObjectMapper()
                .readTree(beginBody).get("tradeId").asLong();

        // The provider's callback is anonymous but signed.
        String callbackBody = "{\"provider\":\"mock\",\"tradeId\":" + tradeId
                + ",\"amountCents\":2790,\"status\":\"SUCCESS\"}";
        mvc.perform(post("/api/payments/callback")
                        .header("X-Signature", hmacHex(callbackBody))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content(callbackBody))
                .andExpect(status().isOk());

        mvc.perform(get("/api/orders/" + orderId).with(payerToken()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.status").value("PAID"));

        // The hold became a sale, not a permanent reservation. The ledger's
        // buckets are shared by every test in this class, so the assertion is
        // on this checkout's own reservation row, not on a global count.
        assertEquals("COMMITTED", reservationStatusOf(orderId), "the hold became a sale");
        assertEquals(1L, ledgerColumn(5001, "sold"), "one unit was sold");

        // The after-sale finds the budget the confirm wrote.
        long lineId = lineIdOf(orderId);
        mvc.perform(post("/api/orders/lines/" + lineId + "/after-sales").with(payerToken())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"quantity\":1,\"reason\":\"坏了\",\"operationId\":\"http-aftersale-1\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.status").value("REQUESTED"));
    }

    /**
     * Fails if a retried confirm tells the buyer to pay an order that is
     * already paid.
     *
     * <p>The confirm is idempotent: the same operation id returns the checkout
     * it already made. That checkout has since been settled, so the response
     * must carry the stored status. A constant {@code PENDING_PAYMENT} — the
     * old behaviour — invites a second payment for an order that is done.
     */
    @Test
    void aReplayedConfirmReportsTheStoredStatus() throws Exception {
        mvc.perform(post("/api/cart/lines").with(replayerToken())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"skuId\":5001,\"productId\":5001,\"shopId\":7,"
                                + "\"quantity\":1,\"operationId\":\"http-add-5\"}"))
                .andExpect(status().isOk());
        String first = mvc.perform(post("/api/checkout").with(replayerToken())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"operationId\":\"http-confirm-5\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        var confirmed = new com.fasterxml.jackson.databind.ObjectMapper().readTree(first);
        long orderId = confirmed.get("orderId").asLong();
        long quoteVersion = confirmed.get("quoteVersion").asLong();
        long tradeId = new com.fasterxml.jackson.databind.ObjectMapper().readTree(
                mvc.perform(post("/api/payments/checkouts/" + orderId + "/begin")
                                .with(replayerToken())
                                .contentType(MediaType.APPLICATION_JSON)
                                .content("{\"amountCents\":2790,\"quoteVersion\":" + quoteVersion
                                        + ",\"operationId\":\"http-pay-5\"}"))
                        .andExpect(status().isOk())
                        .andReturn().getResponse().getContentAsString())
                .get("tradeId").asLong();
        String callbackBody = "{\"provider\":\"mock\",\"tradeId\":" + tradeId
                + ",\"amountCents\":2790,\"status\":\"SUCCESS\"}";
        mvc.perform(post("/api/payments/callback")
                        .header("X-Signature", hmacHex(callbackBody))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content(callbackBody))
                .andExpect(status().isOk());

        // The buyer's page retries the same confirm — a double click, a reload.
        mvc.perform(post("/api/checkout").with(replayerToken())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"operationId\":\"http-confirm-5\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.orderId").value(orderId))
                .andExpect(jsonPath("$.status").value("PAID"));
    }

    /**
     * Fails if the provider's callback settles without its signature. The
     * callback is the only anonymous business path; its HMAC is the fence.
     */
    @Test
    void anUnsignedCallbackDoesNotSettle() throws Exception {
        mvc.perform(post("/api/cart/lines").with(closedToken())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"skuId\":5001,\"productId\":5001,\"shopId\":7,"
                                + "\"quantity\":1,\"operationId\":\"http-add-4\"}"))
                .andExpect(status().isOk());
        String confirmed = mvc.perform(post("/api/checkout").with(closedToken())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"operationId\":\"http-confirm-4\"}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        var confirmedJson = new com.fasterxml.jackson.databind.ObjectMapper().readTree(confirmed);
        long orderId = confirmedJson.get("orderId").asLong();
        long quoteVersion = confirmedJson.get("quoteVersion").asLong();
        String beginBody = mvc.perform(post("/api/payments/checkouts/" + orderId + "/begin")
                        .with(closedToken())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"amountCents\":2790,\"quoteVersion\":" + quoteVersion + ","
                                + "\"operationId\":\"http-pay-4\"}"))
                .andExpect(status().isOk())
                .andReturn().getResponse().getContentAsString();
        long tradeId = new com.fasterxml.jackson.databind.ObjectMapper()
                .readTree(beginBody).get("tradeId").asLong();

        mvc.perform(post("/api/payments/callback")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"provider\":\"mock\",\"tradeId\":" + tradeId
                                + ",\"amountCents\":2790,\"status\":\"SUCCESS\"}"))
                .andExpect(status().isUnauthorized());

        mvc.perform(get("/api/orders/" + orderId).with(closedToken()))
                .andExpect(jsonPath("$.status").value("PENDING_PAYMENT"));
    }

    /**
     * The customer app's catalogue.
     *
     * <p>Fails if the path the customer client calls does not exist: the app
     * asks for {@code /api/catalog/products} and gets the list a page renders —
     * id, shop, name and the current price. A product without a price, or one
     * that is not published, is not an offer and must not be listed.
     */
    @Test
    void aBuyerListsThePublishedCatalogue() throws Exception {
        int availableStock = (int) ledgerColumn(5001, "ordinary_available");
        mvc.perform(get("/api/catalog/products").with(token()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.productId == 5001)].name").value("端到端商品"))
                .andExpect(jsonPath("$[?(@.productId == 5001)].priceCents").value(1990))
                .andExpect(jsonPath("$[?(@.productId == 5001)].shopId").value(7))
                .andExpect(jsonPath("$[?(@.productId == 5001)].shopName").value("端到端店铺"))
                .andExpect(jsonPath("$[?(@.productId == 5001)].spec").value("500ml"))
                .andExpect(jsonPath("$[?(@.productId == 5001)].entitlementKind").value("NONE"))
                .andExpect(jsonPath("$[?(@.productId == 5001)].priceVersion").value(1))
                .andExpect(jsonPath("$[?(@.productId == 5001)].availableStock").value(availableStock))
                .andExpect(jsonPath("$[?(@.productId == 5003)].priceCents").value(990))
                .andExpect(jsonPath("$[?(@.productId == 5003)].priceVersion").value(2))
                .andExpect(jsonPath("$[?(@.productId == 5003)].entitlementKind").value("CREDIT"))
                .andExpect(jsonPath("$[?(@.productId == 5003)].entitlementPlanRef")
                        .value("plan-credit-1000"))
                // A priced draft is not an offer: the page must not show one
                // the preview would refuse.
                .andExpect(jsonPath("$[?(@.productId == 5002)]").isEmpty());
    }

    /** The detail page and the list filters/search read the same offer shape. */
    @Test
    void aBuyerSearchesFiltersAndOpensAProductDetail() throws Exception {
        mvc.perform(get("/api/catalog/products/5003").with(token()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.productId").value(5003))
                .andExpect(jsonPath("$.name").value("AI 积分包"))
                .andExpect(jsonPath("$.spec").value("1000 积分"))
                .andExpect(jsonPath("$.shopName").value("端到端店铺"))
                .andExpect(jsonPath("$.priceCents").value(990))
                .andExpect(jsonPath("$.entitlementKind").value("CREDIT"));

        mvc.perform(get("/api/catalog/products/5002").with(token()))
                .andExpect(status().isNotFound())
                .andExpect(jsonPath("$.error.code").value("NOT_FOUND"));

        mvc.perform(get("/api/catalog/products").param("q", "积分").with(token()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.length()").value(1))
                .andExpect(jsonPath("$[0].productId").value(5003));

        mvc.perform(get("/api/catalog/products").param("kind", "CREDIT").with(token()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.length()").value(1))
                .andExpect(jsonPath("$[0].productId").value(5003));

        mvc.perform(get("/api/catalog/products").param("shopId", "7")
                        .param("sort", "price_desc").param("limit", "1").with(token()))
                .andExpect(status().isOk())
                .andExpect(org.springframework.test.web.servlet.result.MockMvcResultMatchers
                        .header().string("X-Total-Count", "2"))
                .andExpect(jsonPath("$.length()").value(1))
                .andExpect(jsonPath("$[0].productId").value(5001));

        mvc.perform(get("/api/catalog/products").param("kind", "UNKNOWN").with(token()))
                .andExpect(status().isBadRequest())
                .andExpect(jsonPath("$.error.code").value("BAD_REQUEST"));
    }

    /**
     * Fails if another buyer's order is served. The id is guessable; only its
     * owner may read it, and the refusal is the one the domain raises.
     */
    @Test
    void anotherBuyersOrderIsRefused() throws Exception {
        mvc.perform(post("/api/cart/lines").with(token())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"skuId\":5001,\"quantity\":1,\"operationId\":\"http-add-2\"}"))
                .andExpect(status().isOk());
        mvc.perform(post("/api/checkout").with(token())
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"operationId\":\"http-confirm-2\"}"))
                .andExpect(status().isCreated());
        long orderId = orderIdOfLastCheckout();

        mvc.perform(get("/api/orders/" + orderId).with(otherToken()))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /**
     * Fails if a request without a verified caller reaches a handler. The
     * filter chain is what stops it; the controllers assume a principal.
     */
    @Test
    void noTokenIsUnauthorized() throws Exception {
        mvc.perform(get("/api/cart")).andExpect(status().isUnauthorized());
    }

    /** The buyer's own token, as the stub decoder mints it. */
    private static org.springframework.test.web.servlet.request.RequestPostProcessor token() {
        return request -> {
            request.addHeader("Authorization", "Bearer test-token");
            return request;
        };
    }

    /** A second buyer, so an order can belong to someone else. */
    private static org.springframework.test.web.servlet.request.RequestPostProcessor otherToken() {
        return request -> {
            request.addHeader("Authorization", "Bearer other-token");
            return request;
        };
    }

    /** The buyer who pays; their cart holds one unit and no other test touches it. */
    private static org.springframework.test.web.servlet.request.RequestPostProcessor payerToken() {
        return request -> {
            request.addHeader("Authorization", "Bearer payer-token");
            return request;
        };
    }

    /** A buyer of their own, so a replay's cart cannot be the payer's. */
    private static org.springframework.test.web.servlet.request.RequestPostProcessor replayerToken() {
        return request -> {
            request.addHeader("Authorization", "Bearer replayer-token");
            return request;
        };
    }

    /** The buyer whose payment is never signed; a third cart, so no test shares it. */
    private static org.springframework.test.web.servlet.request.RequestPostProcessor closedToken() {
        return request -> {
            request.addHeader("Authorization", "Bearer closed-token");
            return request;
        };
    }

    private static String hmacHex(String body) {
        try {
            javax.crypto.Mac mac = javax.crypto.Mac.getInstance("HmacSHA256");
            mac.init(new javax.crypto.spec.SecretKeySpec(
                    "0123456789abcdef0123456789abcdef".getBytes(java.nio.charset.StandardCharsets.UTF_8),
                    "HmacSHA256"));
            return java.util.HexFormat.of().formatHex(
                    mac.doFinal(body.getBytes(java.nio.charset.StandardCharsets.UTF_8)));
        } catch (java.security.GeneralSecurityException impossible) {
            throw new IllegalStateException(impossible);
        }
    }

    private long ledgerColumn(long skuId, String column) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery(
                        "SELECT " + column + " FROM inventory_ledger WHERE sku_id = " + skuId)) {
            rs.next();
            return rs.getLong(1);
        }
    }

    private long lineIdOf(long checkoutId) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery(
                        "SELECT id FROM order_line WHERE checkout_id = " + checkoutId + " LIMIT 1")) {
            rs.next();
            return rs.getLong(1);
        }
    }

    /**
     * The status of the reservation this checkout took.
     *
     * <p>Read through the durable link, not through a key the test would have
     * to re-derive: the link is what the callback actually uses to find the
     * hold, so a test that found it another way would not prove the link.
     */
    private String reservationStatusOf(long checkoutId) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery("SELECT r.status FROM inventory_reservation r"
                        + " JOIN checkout_reservation cr ON cr.reservation_id = r.id"
                        + " WHERE cr.checkout_id = " + checkoutId + " LIMIT 1")) {
            rs.next();
            return rs.getString(1);
        }
    }

    private long orderIdOfLastCheckout() throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery("SELECT MAX(id) FROM checkout")) {
            rs.next();
            return rs.getLong(1);
        }
    }

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    private static Connection openAsRoot() throws SQLException {
        String url = "jdbc:mysql://" + MYSQL.getHost() + ":" + MYSQL.getMappedPort(3306) + "/";
        return DriverManager.getConnection(url, "root", MYSQL.getPassword());
    }

    /** The principal the stub's token maps to, for a test that needs to name it. */
    static PrincipalContext buyer() {
        return new PrincipalContext(BUYER, ISSUER, List.of("customer"),
                Instant.parse("2030-01-01T00:00:00Z"), false);
    }
}
