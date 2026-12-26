package com.frostloom.market.trade;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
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
import org.springframework.test.web.servlet.request.RequestPostProcessor;
import org.testcontainers.containers.MySQLContainer;

/**
 * The operator's seckill view over HTTP.
 *
 * <p>The service tests pin the rules and the persistence test pins the SQL; what
 * this adds is the seams: the role is read from the verified token, a merchant is
 * refused at the fence, a campaign close actually returns stock through the
 * ledger, and the close leaves a real {@code governance_audit} row.
 *
 * <p>The close matters most. It moves units from the campaign bucket back to
 * ordinary stock, and the audit entry is the only record of who asked; an
 * in-memory audit cannot prove the write reaches the table the appeal process
 * reads.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=false",
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    "market.payment.callback-secret=0123456789abcdef0123456789abcdef",
})
@AutoConfigureMockMvc
class SeckillOperationsHttpTest {

    private static final String ISSUER = "https://issuer.example/realms/my-market";
    private static final String OPERATOR = "seckill-operator-1";
    private static final String MERCHANT = "seckill-owner-1";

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
        registry.add("commerce.coupons.ledger-url", SeckillOperationsHttpTest::ledgerUrl);
        registry.add("commerce.coupons.ledger-username", MYSQL::getUsername);
        registry.add("commerce.coupons.ledger-password", MYSQL::getPassword);
    }

    private static String ledgerUrl() {
        return "jdbc:mysql://" + MYSQL.getHost() + ":" + MYSQL.getMappedPort(3306) + "/commerce";
    }

    @TestConfiguration
    static class DecoderStub {
        private static final Map<String, List<String>> TOKENS = Map.of(
                "operator-token", List.of(OPERATOR, "platform-operator"),
                "merchant-token", List.of(MERCHANT, "customer", "merchant-user"));

        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                List<String> claims = TOKENS.get(token);
                if (claims == null) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException(
                            "the stub accepts two tokens");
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
            "db/migration/V6__seckill_reservation.sql",
            "db/migration/V11__fulfillment_lease.sql",
            "db/migration/V14__seckill_item_snapshot.sql",
            "db/migration/V15__seckill_payment_lifecycle.sql",
            "db/migration/V16__seckill_release_resellable.sql",
            "db/migration/V17__seckill_refund.sql",
            "db/migration/V18__seckill_refund_execution.sql"}) {
            for (String sql : MigrationSql.statements(migration)) {
                execute(openTrade(), sql);
            }
        }
        // The core schema, in its own database as the deployment has it. The
        // audit store connects as the ledger account; the trade account holds
        // no grant on it in production, so the test grants it explicitly.
        executeRoot(null, "CREATE DATABASE commerce");
        for (String sql : MigrationSql.statements("db/migration/V4__review_messaging_governance.sql")) {
            executeRoot("USE commerce", sql);
        }
        executeRoot(null, "GRANT SELECT, INSERT ON commerce.governance_audit TO 'trade'@'%'");
    }

    @Autowired
    private MockMvc mvc;

    /**
     * Fails if a merchant can read the campaign view. The allocations are the
     * platform's stock split; a seller must not see every shop's campaign.
     */
    @Test
    void aMerchantCannotReadTheCampaigns() throws Exception {
        allocation(9301L, 10L, 2L, 1L);

        mvc.perform(get("/api/seckill/campaigns").with(token("merchant-token")))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
        mvc.perform(get("/api/seckill/poison").with(token("merchant-token")))
                .andExpect(status().isForbidden());
    }

    /** No token carries the platform-operator role and reads campaigns. */
    @Test
    void noTokenActsAsLocalOperator() throws Exception {
        mvc.perform(get("/api/seckill/campaigns")).andExpect(status().isOk());
    }

    /**
     * Fails if the reconciliation is not served, or if the activity filter is
     * not passed through. This is the read that makes a stuck campaign visible.
     */
    @Test
    void anOperatorReadsTheCampaigns() throws Exception {
        long id = allocation(9302L, 10L, 2L, 1L);

        mvc.perform(get("/api/seckill/campaigns").param("activityId", "9302")
                        .with(token("operator-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.allocationId == " + id + ")].quantity").value(10))
                .andExpect(jsonPath("$[?(@.allocationId == " + id + ")].held").value(2))
                .andExpect(jsonPath("$[?(@.allocationId == " + id + ")].returned").value(1))
                .andExpect(jsonPath("$[?(@.allocationId == " + id + ")].sellable").value(8))
                .andExpect(jsonPath("$[?(@.allocationId == " + id + ")].reservationCount").value(2));
    }

    /** Fails if a reservation list is not scoped to its allocation. */
    @Test
    void anOperatorReadsTheReservations() throws Exception {
        long id = allocation(9303L, 10L, 2L, 0L);

        mvc.perform(get("/api/seckill/campaigns/" + id + "/reservations")
                        .with(token("operator-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.length()").value(2))
                .andExpect(jsonPath("$[0].allocationId").value(id))
                .andExpect(jsonPath("$[0].seckillPriceCents").value(1990));
    }

    /**
     * Fails if the poison log is unreadable. A refused command is the one an
     * operator has to act on; without the read it is only in the table.
     */
    @Test
    void anOperatorReadsThePoisonLog() throws Exception {
        try (Connection connection = openTrade();
                PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO inbox_failure (topic, message_id, event_id, payload_sha,"
                                + " payload_len, reason) VALUES ('mall_seckill_orders_v2', ?,"
                                + " 'V9', 'abc123', 42, 'allocation was never issued')")) {
            insert.setString(1, "msg-http-" + System.nanoTime());
            insert.executeUpdate();
        }

        mvc.perform(get("/api/seckill/poison").with(token("operator-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.reason == 'allocation was never issued')]").exists());
    }

    /**
     * Fails if a merchant can end a campaign. Closing moves stock between
     * ledgers; that is the platform's decision about its own inventory.
     */
    @Test
    void aMerchantCannotCloseACampaign() throws Exception {
        long id = allocation(9304L, 10L, 2L, 1L);

        mvc.perform(post("/api/seckill/campaigns/" + id + "/close").with(token("merchant-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"activityId\":9304}"))
                .andExpect(status().isForbidden());

        assertEquals(1L, returnedOf(id), "nothing moved");
        assertEquals(0, auditRows(id));
    }

    /**
     * Fails if closing does not return the remainder to ordinary stock, or does
     * not leave the audit row the appeal process reads.
     */
    @Test
    void anOperatorClosesACampaignAndItIsAudited() throws Exception {
        long id = allocation(9305L, 10L, 2L, 1L);
        long sku = skuOf(id);
        // The ledger's conservation sum must hold before the close, or the
        // update is refused by the check constraint rather than by the close.
        // 10 allocated = 10 traceable; the close moves the 8 unsold units back.
        execute(openTrade(), "INSERT INTO inventory_ledger (sku_id, ordinary_available,"
                + " seckill_allocated, traceable_total) VALUES (" + sku + ", 0, 10, 10)");

        mvc.perform(post("/api/seckill/campaigns/" + id + "/close").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"activityId\":9305}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.allocationId").value(id))
                .andExpect(jsonPath("$.activityId").value(9305))
                .andExpect(jsonPath("$.returnedQuantity").value(8));

        assertEquals(9L, returnedOf(id), "the movement counter records the campaign remainder");
        assertEquals(8L, ordinaryOf(sku), "the unsold remainder is ordinary stock again");
        assertEquals(1, auditRows(id), "a close must leave one audit entry");
        assertEquals("seckill.close", auditAction(id));
        assertEquals(OPERATOR, auditActor(id));
        assertEquals("activity=9305 returned=8", auditDetail(id));
    }

    /** Fails if an unknown allocation is closed as if it existed. */
    @Test
    void anUnknownAllocationIsMissing() throws Exception {
        mvc.perform(post("/api/seckill/campaigns/999999/close").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"activityId\":9306}"))
                .andExpect(status().isNotFound())
                .andExpect(jsonPath("$.error.code").value("NOT_FOUND"));
    }

    /**
     * Fails if a close under the wrong activity is accepted. The allocation
     * belongs to one campaign; closing it under another would return stock that
     * campaign still needs.
     */
    @Test
    void aCloseForTheWrongActivityIsAConflict() throws Exception {
        long id = allocation(9307L, 10L, 2L, 1L);

        mvc.perform(post("/api/seckill/campaigns/" + id + "/close").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"activityId\":9999}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("ILLEGAL_STATE"));

        assertEquals(1L, returnedOf(id), "nothing moved");
        assertEquals(0, auditRows(id));
    }

    // ---- helpers ----

    private static RequestPostProcessor token(String token) {
        return request -> {
            request.addHeader("Authorization", "Bearer " + token);
            return request;
        };
    }

    /**
     * Seeds an allocation bound to an activity, plus two reservations.
     *
     * <p>The reservation count is what the campaign view aggregates, so the
     * fixtures have to produce real rows rather than a counter.
     */
    private static long allocation(long activityId, long quantity, long held, long returned)
            throws SQLException {
        long sku = 8000L + System.nanoTime() % 100000;
        long allocationId;
        try (Connection connection = openTrade();
                PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO inventory_allocation (sku_id, quantity, returned, held,"
                                + " activity_id, campaign_ref, idem_key)"
                                + " VALUES (?, ?, ?, ?, ?, 'campaign-http', ?)",
                        Statement.RETURN_GENERATED_KEYS)) {
            insert.setLong(1, sku);
            insert.setLong(2, quantity);
            insert.setLong(3, returned);
            insert.setLong(4, held);
            insert.setLong(5, activityId);
            insert.setString(6, "alloc-http-" + sku + "-" + System.nanoTime());
            insert.executeUpdate();
            try (ResultSet keys = insert.getGeneratedKeys()) {
                keys.next();
                allocationId = keys.getLong(1);
            }
        }
        for (int i = 0; i < 2; i++) {
            reservation(allocationId, activityId, sku);
        }
        return allocationId;
    }

    private static void reservation(long allocationId, long activityId, long sku)
            throws SQLException {
        try (Connection connection = openTrade();
                PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO seckill_reservation (reservation_id, allocation_id, activity_id,"
                                + " sku_id, quantity, seckill_price_cent, ordinary_price_cent,"
                                + " promotion_version, accepted_at_ms, released, released_at)"
                                + " VALUES (?, ?, ?, ?, 1, 1990, 2990, 3, 1765000000000, ?, ?)")) {
            insert.setString(1, "R" + allocationId + "-" + System.nanoTime());
            insert.setLong(2, allocationId);
            insert.setLong(3, activityId);
            insert.setLong(4, sku);
            boolean released = System.nanoTime() % 2 == 0;
            insert.setBoolean(5, released);
            if (released) {
                insert.setTimestamp(6, new java.sql.Timestamp(1765000100000L));
            } else {
                insert.setNull(6, java.sql.Types.TIMESTAMP);
            }
            insert.executeUpdate();
        }
    }

    private static long skuOf(long allocationId) throws SQLException {
        return Long.parseLong(single(
                "SELECT sku_id FROM trade.inventory_allocation WHERE id = " + allocationId));
    }

    private static long returnedOf(long allocationId) throws SQLException {
        return Long.parseLong(single(
                "SELECT returned FROM trade.inventory_allocation WHERE id = " + allocationId));
    }

    private static long ordinaryOf(long sku) throws SQLException {
        return Long.parseLong(single(
                "SELECT ordinary_available FROM trade.inventory_ledger WHERE sku_id = " + sku));
    }

    private static int auditRows(long id) throws SQLException {
        return Integer.parseInt(single(
                "SELECT COUNT(*) FROM commerce.governance_audit WHERE object_type = 'seckill'"
                        + " AND object_id = " + id));
    }

    private static String auditAction(long id) throws SQLException {
        return single("SELECT action FROM commerce.governance_audit WHERE object_type = 'seckill'"
                + " AND object_id = " + id + " ORDER BY id DESC LIMIT 1");
    }

    private static String auditActor(long id) throws SQLException {
        return single("SELECT actor_subject_id FROM commerce.governance_audit"
                + " WHERE object_type = 'seckill' AND object_id = " + id
                + " ORDER BY id DESC LIMIT 1");
    }

    private static String auditDetail(long id) throws SQLException {
        return single("SELECT detail FROM commerce.governance_audit WHERE object_type = 'seckill'"
                + " AND object_id = " + id + " ORDER BY id DESC LIMIT 1");
    }

    private static String single(String sql) throws SQLException {
        try (Connection connection = openRoot();
                Statement statement = connection.createStatement();
                ResultSet rows = statement.executeQuery(sql)) {
            rows.next();
            return rows.getString(1);
        }
    }

    private static Connection openTrade() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    private static Connection openRoot() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), "root", MYSQL.getPassword());
    }

    private static void execute(Connection connection, String sql) throws SQLException {
        try (Statement statement = connection.createStatement()) {
            statement.execute(sql);
        }
    }

    private static void executeRoot(String sql, String statement) throws SQLException {
        try (Connection connection = openRoot(); Statement runner = connection.createStatement()) {
            if (sql != null) {
                runner.execute(sql);
            }
            runner.execute(statement);
        }
    }
}
