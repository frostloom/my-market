package com.frostloom.market.trade.checkout;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.marketing.CouponLedgerService;
import com.frostloom.market.marketing.JdbcCouponStore;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Instant;
import java.util.List;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The production coupon port, against the real ledger tables.
 *
 * <p>Trade holds no write grant on the coupon tables; the port talks to the
 * ledger under the edge account, which owns them. What this class pins is the
 * contract checkout depends on: a quote is the ledger's sum for the buyer's
 * own available coupons, the reserve is idempotent on the operation id, and a
 * release gives the coupon back.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class LedgerCouponPortTest {

    private static final String SUBJECT = "buyer-1";

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcCouponStore store;
    private static LedgerCouponPort port;

    private long couponId;

    @BeforeAll
    static void setUp() throws Exception {
        apply("db/migration/V1__account_merchant.sql");
        apply("db/migration/V2__catalog_pricing.sql");
        apply("db/migration/V3__coupons_welfare.sql");
        store = new JdbcCouponStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        port = new LedgerCouponPort(new CouponLedgerService(store, key -> true));
    }

    @BeforeEach
    void seedCoupon() {
        long templateId = store.insertTemplate("新客券", 500L, 1, 100,
                Instant.parse("2026-01-01T00:00:00Z"), Instant.parse("2027-01-01T00:00:00Z"), true);
        couponId = store.insert(SUBJECT, templateId, "claim-" + System.nanoTime());
    }

    /**
     * Fails if the quote is computed by Trade rather than read from the ledger.
     * The discount must be the template's own amount.
     */
    @Test
    void theQuoteIsTheLedgersOwnAmount() {
        assertEquals(500L, port.quote(SUBJECT, List.of(couponId)));
    }

    /**
     * Fails if a coupon the buyer does not own is quoted. The ledger checks
     * ownership, so a coupon id from a request body cannot spend another
     * buyer's coupon.
     */
    @Test
    void aCouponOfAnotherSubjectIsRefused() {
        assertThrows(CouponRejectedException.class,
                () -> port.quote("someone-else", List.of(couponId)));
    }

    /**
     * Fails if the reserve is not idempotent on the operation id. A retried
     * confirm must leave the coupon locked once, not throw on the second call.
     */
    @Test
    void aReserveIsIdempotentOnTheOperation() throws Exception {
        port.reserve(SUBJECT, 4242L, List.of(couponId), "op-1");
        port.reserve(SUBJECT, 4242L, List.of(couponId), "op-1");

        assertEquals("LOCKED", status(couponId));
        assertEquals("4242", checkoutOf(couponId));
    }

    /**
     * Fails if the reserve is not keyed by the buyer. A coupon locked by one
     * subject must not be lockable under another subject's command.
     */
    @Test
    void aReserveForAnotherSubjectIsRefused() {
        assertThrows(CouponRejectedException.class,
                () -> port.reserve("someone-else", 4242L, List.of(couponId), "op-1"));
        assertEquals("AVAILABLE", status(couponId), "the refused reserve changed nothing");
    }

    /**
     * Fails if a release leaves the coupon locked. A confirm that failed to
     * write must give the coupon back, or it is out of circulation for good.
     */
    @Test
    void aReleaseGivesTheCouponBack() {
        port.reserve(SUBJECT, 4242L, List.of(couponId), "op-1");

        port.release(4242L, "op-1");

        assertEquals("AVAILABLE", status(couponId));
    }

    /**
     * Fails if a commit leaves the coupon locked instead of redeeming it. A
     * paid order's coupon is spent.
     */
    @Test
    void aCommitRedeemsTheLockedCoupon() {
        port.reserve(SUBJECT, 4242L, List.of(couponId), "op-1");

        port.commit(4242L, "op-1");

        assertEquals("REDEEMED", status(couponId));
    }

    /**
     * Fails if a quote of a coupon the ledger does not know is accepted. An
     * unknown id has no amount, and charging full price while showing a
     * discount would be the worst of both.
     */
    @Test
    void anUnknownCouponIsRefused() {
        assertThrows(CouponRejectedException.class,
                () -> port.quote(SUBJECT, List.of(9_999_999L)));
    }

    /**
     * Fails if checkout cannot read the compensation rule it needs to freeze
     * with the order.
     */
    @Test
    void theCompensationRuleIsReadFromTheTemplateAtConfirm() {
        assertEquals(List.of(new CouponPort.CompensationRule(couponId, true)),
                port.compensationRules(SUBJECT, List.of(couponId)));
    }

    /**
     * Fails if a frozen rule allowing compensation does not reach the ledger,
     * or if the ledger acknowledges the replacement in its compensation row.
     */
    @Test
    void compensatingARedeemedCouponIssuesAndRecordsTheReplacement() throws Exception {
        port.reserve(SUBJECT, 4242L, List.of(couponId), "op-1");
        port.commit(4242L, "op-1");

        long replacement = port.compensateRefund(9001L, "refund-op", couponId, true);

        assertEquals(true, replacement > 0, "a replacement coupon is issued");
        assertEquals("2", query("SELECT COUNT(*) FROM coupon_instance WHERE subject_id = 'buyer-1'"
                + " AND template_id = (SELECT template_id FROM coupon_instance WHERE id = " + couponId + ")"));
        assertEquals("ISSUED", query("SELECT status FROM coupon_compensation WHERE refund_id = 9001"));
        assertEquals(replacement, port.compensateRefund(9001L, "refund-op", couponId, true),
                "replaying an issued compensation returns the same replacement");
        assertEquals("2", query("SELECT COUNT(*) FROM coupon_instance WHERE subject_id = 'buyer-1'"
                + " AND template_id = (SELECT template_id FROM coupon_instance WHERE id = " + couponId + ")"));
    }

    /**
     * Fails if the ledger issues a replacement after the frozen rule disallows
     * it, or leaves the disallowed outcome unrecorded.
     */
    @Test
    void aFrozenRuleThatDisallowsRecordsNotAllowed() throws Exception {
        long templateId = store.insertTemplate("不可补", 500L, 1, 10,
                Instant.parse("2026-01-01T00:00:00Z"), Instant.parse("2027-01-01T00:00:00Z"), true);
        long coupon = store.insert(SUBJECT, templateId, "claim-" + System.nanoTime());
        port.reserve(SUBJECT, 4243L, List.of(coupon), "op-1");
        port.commit(4243L, "op-1");

        long replacement = port.compensateRefund(9002L, "refund-op", coupon, false);

        assertEquals(0L, replacement, "the disallowed rule issues nothing");
        assertEquals("1", query("SELECT COUNT(*) FROM coupon_instance WHERE template_id = "
                + templateId));
        assertEquals("NOT_ALLOWED",
                query("SELECT status FROM coupon_compensation WHERE refund_id = 9002"));
    }

    // ---- helpers ----

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    private static String status(long instanceId) {
        return query("SELECT status FROM coupon_instance WHERE id = " + instanceId);
    }

    private static String checkoutOf(long instanceId) {
        return query("SELECT checkout_id FROM coupon_instance WHERE id = " + instanceId);
    }

    private static String query(String sql) {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                ResultSet rows = statement.executeQuery(sql)) {
            rows.next();
            return rows.getString(1);
        } catch (SQLException e) {
            throw new IllegalStateException(e);
        }
    }

    private static void apply(String resource) throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            for (String sql : split(resource)) {
                statement.execute(sql);
            }
        }
    }

    private static List<String> split(String resource) throws IOException {
        try (InputStream in = LedgerCouponPortTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            if (in == null) {
                throw new IOException("missing resource " + resource);
            }
            String sql = new String(in.readAllBytes(), StandardCharsets.UTF_8);
            // The migration files use `;` as a statement separator outside
            // comments and string literals; the harness's splitter is shared
            // with the other persistence tests.
            return com.frostloom.market.trade.MigrationSql.statements(resource);
        }
    }
}
