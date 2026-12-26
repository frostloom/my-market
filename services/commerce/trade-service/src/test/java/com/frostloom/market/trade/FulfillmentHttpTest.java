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
 * The operator's fulfilment queue over HTTP.
 *
 * <p>The service tests pin the rules and the persistence test pins the SQL; what
 * this adds is the seams: the role is read from the verified token, a merchant
 * is refused at the fence rather than inside the service, and a retry leaves a
 * real {@code governance_audit} row in the core schema.
 *
 * <p>The audit row matters most. A retry is a second attempt at moving money or
 * goods, and the entry is the only record of who asked for it; a unit test with
 * an in-memory audit cannot prove the write reaches the table the appeal
 * process reads.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=false",
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    "market.payment.callback-secret=0123456789abcdef0123456789abcdef",
})
@AutoConfigureMockMvc
class FulfillmentHttpTest {

    private static final String ISSUER = "https://issuer.example/realms/my-market";
    private static final String OPERATOR = "fulfilment-operator-1";
    private static final String MERCHANT = "fulfilment-owner-1";

    /** Every seeded unit gets its own line; the unique key is on (order, line). */
    private static final java.util.concurrent.atomic.AtomicLong NEXT_LINE =
            new java.util.concurrent.atomic.AtomicLong(1);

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
        registry.add("commerce.coupons.ledger-url", FulfillmentHttpTest::ledgerUrl);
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
            "db/migration/V4__fulfillment.sql",
            "db/migration/V11__fulfillment_lease.sql"}) {
            for (String sql : MigrationSql.statements(migration)) {
                execute(openTrade(), sql);
            }
        }
        // The core schema, in its own database as the deployment has it. The
        // audit store connects as the ledger account; the trade account holds
        // no grant on it in production, so the test grants it explicitly.
        executeRoot(null, "CREATE DATABASE commerce");
        for (String migration : new String[] {"db/migration/V4__review_messaging_governance.sql"}) {
            for (String sql : MigrationSql.statements(migration)) {
                executeRoot("USE commerce", sql);
            }
        }
        executeRoot(null, "GRANT SELECT, INSERT ON commerce.governance_audit TO 'trade'@'%'");
    }

    @Autowired
    private MockMvc mvc;

    /**
     * Fails if a merchant can read the platform's backlog. The queue shows every
     * shop's failures; a seller must not see them.
     */
    @Test
    void aMerchantCannotReadTheQueue() throws Exception {
        task("FAILED");

        mvc.perform(get("/api/fulfillment/queue").with(token("merchant-token")))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /** No token carries the platform-operator role and reads the queue. */
    @Test
    void noTokenActsAsLocalOperator() throws Exception {
        mvc.perform(get("/api/fulfillment/queue")).andExpect(status().isOk());
    }

    /**
     * Fails if the queue is not reachable at all, or if it shows a resolved
     * unit. This is the read that makes a FAILED grant discoverable.
     */
    @Test
    void anOperatorReadsTheUnresolvedQueue() throws Exception {
        long failed = task("FAILED");
        long delivered = task("DELIVERED");

        mvc.perform(get("/api/fulfillment/queue").with(token("operator-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.taskId == " + failed + ")].state").value("FAILED"))
                .andExpect(jsonPath("$[?(@.taskId == " + failed + ")].lastError").value("boom"))
                .andExpect(jsonPath("$[?(@.taskId == " + failed + ")].retryable").value(true))
                .andExpect(jsonPath("$[?(@.taskId == " + delivered + ")]").isEmpty());
    }

    /** Fails if the state filter is not passed through. */
    @Test
    void theQueueFiltersByState() throws Exception {
        long failed = task("FAILED");
        long unknown = task("RESULT_UNKNOWN");

        mvc.perform(get("/api/fulfillment/queue").param("state", "RESULT_UNKNOWN")
                        .with(token("operator-token")))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.taskId == " + unknown + ")]").exists())
                .andExpect(jsonPath("$[?(@.taskId == " + failed + ")]").isEmpty());
    }

    /** Fails if a bad filter is served as an empty queue. */
    @Test
    void anUnknownStateIsABadRequest() throws Exception {
        mvc.perform(get("/api/fulfillment/queue").param("state", "FAILD")
                        .with(token("operator-token")))
                .andExpect(status().isBadRequest())
                .andExpect(jsonPath("$.error.code").value("BAD_REQUEST"));
    }

    /**
     * Fails if a retry does not revive the unit, does not answer with the new
     * version, or does not write the audit row the appeal process reads.
     */
    @Test
    void anOperatorRetriesAFailedUnitAndTheRetryIsAudited() throws Exception {
        long id = task("FAILED");

        mvc.perform(post("/api/fulfillment/" + id + "/retry").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.state").value("READY"))
                .andExpect(jsonPath("$.attempts").value(0))
                .andExpect(jsonPath("$.version").value(2));

        assertEquals("READY", state(id));
        assertEquals(0, attempts(id));
        assertEquals(1, auditRows(id), "a retry must leave one audit entry");
        assertEquals("fulfillment.retry", auditAction(id));
        assertEquals(OPERATOR, auditActor(id));
    }

    /**
     * Fails if a stale retry overwrites a newer state. Two operators on one row
     * must not both revive it.
     */
    @Test
    void aStaleRetryIsAConflict() throws Exception {
        long id = task("FAILED");

        mvc.perform(post("/api/fulfillment/" + id + "/retry").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isOk());

        mvc.perform(post("/api/fulfillment/" + id + "/retry").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("CONFLICT"));
    }

    /**
     * Fails if a delivered unit can be re-queued. The retry would be a second
     * attempt at money already moved.
     */
    @Test
    void aDeliveredUnitCannotBeRetried() throws Exception {
        long id = task("DELIVERED");

        mvc.perform(post("/api/fulfillment/" + id + "/retry").with(token("operator-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("ILLEGAL_STATE"));
    }

    /**
     * Fails if a merchant can revive a unit. The retry moves money or goods and
     * is the platform's call.
     */
    @Test
    void aMerchantCannotRetry() throws Exception {
        long id = task("FAILED");

        mvc.perform(post("/api/fulfillment/" + id + "/retry").with(token("merchant-token"))
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isForbidden());

        assertEquals("FAILED", state(id));
        assertEquals(0, auditRows(id));
    }

    // ---- helpers ----

    private static RequestPostProcessor token(String token) {
        return request -> {
            request.addHeader("Authorization", "Bearer " + token);
            return request;
        };
    }

    /** Seeds one task in a named state at version 1 with three attempts. */
    private static long task(String state) throws SQLException {
        // The context and its database are shared by the class, and
        // (order_id, line_id) is unique: each seeded unit gets its own line.
        long line = NEXT_LINE.getAndIncrement();
        try (Connection connection = openTrade();
                PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO fulfillment_task"
                                + " (group_id, order_id, line_id, kind, quantity, amount_cents, state,"
                                + " attempts, version, last_error)"
                                + " VALUES (1, 100, ?, 'AI_CREDIT', 1, 1990, ?, 3, 1, 'boom')",
                        Statement.RETURN_GENERATED_KEYS)) {
            insert.setLong(1, line);
            insert.setString(2, state);
            insert.executeUpdate();
            try (ResultSet keys = insert.getGeneratedKeys()) {
                keys.next();
                return keys.getLong(1);
            }
        }
    }

    private static String state(long id) throws SQLException {
        return single("SELECT state FROM trade.fulfillment_task WHERE id = " + id);
    }

    private static int attempts(long id) throws SQLException {
        return Integer.parseInt(single("SELECT attempts FROM trade.fulfillment_task WHERE id = " + id));
    }

    private static int auditRows(long id) throws SQLException {
        return Integer.parseInt(single(
                "SELECT COUNT(*) FROM commerce.governance_audit WHERE object_type = 'fulfillment'"
                        + " AND object_id = " + id));
    }

    private static String auditAction(long id) throws SQLException {
        return single("SELECT action FROM commerce.governance_audit WHERE object_type = 'fulfillment'"
                + " AND object_id = " + id + " ORDER BY id DESC LIMIT 1");
    }

    private static String auditActor(long id) throws SQLException {
        return single("SELECT actor_subject_id FROM commerce.governance_audit"
                + " WHERE object_type = 'fulfillment' AND object_id = " + id
                + " ORDER BY id DESC LIMIT 1");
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
