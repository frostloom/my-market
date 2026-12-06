package com.frostloom.market.trade;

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
})
@AutoConfigureMockMvc
class TradeHttpFlowTest {

    private static final String ISSUER = "https://issuer.example/realms/my-market";
    private static final String BUYER = "http-buyer-1";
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
     * Accepts two fixed tokens, one per buyer, and rejects anything else.
     *
     * <p>Two buyers, not one: the ownership check can only be exercised by a
     * caller who is not the order's owner.
     */
    @TestConfiguration
    static class DecoderStub {
        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                String subject = "test-token".equals(token) ? BUYER
                        : "other-token".equals(token) ? OTHER : null;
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
            "db/migration/V9__cart.sql"}) {
            for (String sql : MigrationSql.statements(migration)) {
                try (Connection connection = open(); Statement statement = connection.createStatement()) {
                    statement.execute(sql);
                }
            }
        }
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("CREATE DATABASE commerce");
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
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("GRANT SELECT ON commerce.product TO 'trade'@'%'");
            statement.execute("GRANT SELECT ON commerce.sku_price TO 'trade'@'%'");
            // Stock the SKU through the trade account's own ledger, so the
            // reservation has something to take.
            statement.execute("USE trade");
            statement.execute("INSERT INTO inventory_ledger (sku_id, ordinary_available,"
                    + " traceable_total) VALUES (5001, 10, 10)");
        }
        // A published product with a price, in the catalog's own schema.
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("USE commerce");
            statement.execute("INSERT INTO product (id, shop_id, name, spec, ai_product,"
                    + " entitlement_plan_ref, entitlement_kind, status, version)"
                    + " VALUES (5001, 7, '端到端商品', '500ml', 0, NULL, 'NONE', 'PUBLISHED', 1)");
            statement.execute("INSERT INTO sku_price (sku_id, version, price_cents)"
                    + " VALUES (5001, 1, 1990)");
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

        // The order is read back as its owner sees it.
        long orderId = orderIdOfLastCheckout();
        mvc.perform(get("/api/orders/" + orderId).with(token()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.orderId").value(orderId))
                .andExpect(jsonPath("$.lines[0].allocatedCents").value(4780));

        mvc.perform(get("/api/orders").with(token()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[0].orderId").value(orderId));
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
