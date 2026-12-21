package com.frostloom.market.marketing;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.Callable;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The coupon ledger against a real MySQL.
 *
 * <p>Redis's gate is tested in memory; this class proves the authority. The
 * claim budget is a conditional decrement, the lock is a status-conditional
 * update, and the ledger's unique key is what makes a retried movement a no-op.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class CouponPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcCouponStore store;
    private static CouponLedgerService service;

    @BeforeAll
    static void setUp() throws Exception {
        apply("db/migration/V1__account_merchant.sql");
        apply("db/migration/V2__catalog_pricing.sql");
        apply("db/migration/V3__coupons_welfare.sql");
        store = new JdbcCouponStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        service = new CouponLedgerService(store, key -> true);
    }

    @AfterAll
    static void tearDown() {
        store.close();
    }

    private long templateId;

    @BeforeEach
    void seedTemplate() {
        templateId = store.insertTemplate("新客券", 500L, 1, 3,
                Instant.parse("2026-01-01T00:00:00Z"), Instant.parse("2027-01-01T00:00:00Z"), true);
    }

    /**
     * Fails if the template budget is not enforced by the database. Redis
     * admitted six claims for a budget of three; the fourth must be refused.
     */
    @Test
    void theTemplateBudgetIsEnforcedBeyondAdmission() {
        for (int i = 0; i < 3; i++) {
            store.insert("subject-" + i, templateId, "claim-" + i);
        }

        assertThrows(IllegalStateException.class,
                () -> store.insert("subject-3", templateId, "claim-3"));
        assertEquals(3, store.claimed(templateId), "the budget is exactly spent");
    }

    /**
     * Fails if concurrent claims overspend the budget. Six subjects race for
     * three instances; the conditional decrement lets exactly three through.
     */
    @Test
    void concurrentClaimsNeverOverspendTheBudget() throws Exception {
        int claimants = 6;
        ExecutorService pool = Executors.newFixedThreadPool(claimants);
        CountDownLatch start = new CountDownLatch(1);
        AtomicInteger accepted = new AtomicInteger();
        List<Future<?>> futures = new ArrayList<>();
        try {
            for (int i = 0; i < claimants; i++) {
                String subject = "racer-" + i;
                futures.add(pool.submit((Callable<Void>) () -> {
                    start.await();
                    try {
                        store.insert(subject, templateId, "claim");
                        accepted.incrementAndGet();
                    } catch (RuntimeException refused) {
                        // The budget is gone.
                    }
                    return null;
                }));
            }
            start.countDown();
            for (Future<?> future : futures) {
                future.get(30, TimeUnit.SECONDS);
            }
        } finally {
            pool.shutdownNow();
        }

        assertEquals(3, accepted.get(), "exactly the budget may be claimed");
        assertEquals(3, store.claimed(templateId));
    }

    /**
     * Fails if the per-subject limit is only a read-then-insert check. Two
     * concurrent claims by one subject with different keys both pass a count
     * that neither has yet written; the database must refuse the second.
     */
    @Test
    void concurrentClaimsByOneSubjectCannotExceedTheLimit() throws Exception {
        long roomy = store.insertTemplate("限领一张", 500L, 1, 10,
                Instant.parse("2026-01-01T00:00:00Z"), Instant.parse("2027-01-01T00:00:00Z"), true);
        int racers = 4;
        ExecutorService pool = Executors.newFixedThreadPool(racers);
        CountDownLatch start = new CountDownLatch(1);
        AtomicInteger accepted = new AtomicInteger();
        List<Future<?>> futures = new ArrayList<>();
        try {
            for (int i = 0; i < racers; i++) {
                String key = "subject-claim-" + i;
                futures.add(pool.submit((Callable<Void>) () -> {
                    start.await();
                    try {
                        store.insert("greedy-subject", roomy, key);
                        accepted.incrementAndGet();
                    } catch (RuntimeException refused) {
                        // The per-subject limit refused this one.
                    }
                    return null;
                }));
            }
            start.countDown();
            for (Future<?> future : futures) {
                future.get(30, TimeUnit.SECONDS);
            }
        } finally {
            pool.shutdownNow();
        }

        assertEquals(1, accepted.get(), "one subject may hold one of a limit-1 template");
        assertEquals(1, store.countForSubject("greedy-subject", roomy));
        assertEquals(1, store.claimed(roomy), "the refused claims release their budget");
        // The budget is still claimable by someone else; a refused claim must
        // not have consumed it.
        assertTrue(store.insert("another-subject", roomy, "other-claim") > 0);
    }

    /**
     * Fails if two checkouts can lock one coupon. The status condition is what
     * makes exactly one of them win.
     */
    @Test
    void onlyOneCheckoutCanLockACoupon() {
        long coupon = store.insert("subject-1", templateId, "claim-1");

        assertTrue(store.lock(coupon, 5001L, "op-1"));
        assertFalse(store.lock(coupon, 6001L, "op-2"), "the second lock must lose");
        assertEquals(5001L, store.find(coupon).orElseThrow().checkoutId());
    }

    /**
     * Fails if a redeemed coupon can be released. Redemption is terminal; a
     * stale release must match no row.
     */
    @Test
    void aRedeemedCouponCannotBeReleased() {
        long coupon = store.insert("subject-1", templateId, "claim-1");
        store.lock(coupon, 5001L, "op-1");
        store.redeem(coupon, 5001L);

        store.release(coupon, 5001L, false);

        assertEquals("REDEEMED", store.find(coupon).orElseThrow().status());
    }

    /**
     * Fails if a retried redeem appends a second ledger movement. The unique key
     * on {@code (instance, event, operation)} is the deduplicator.
     */
    @Test
    void aRetriedRedeemRecordsOneMovement() {
        long coupon = store.insert("subject-1", templateId, "claim-1");
        store.lock(coupon, 5001L, "op-1");
        store.redeem(coupon, 5001L);
        store.redeem(coupon, 5001L);

        assertEquals(List.of("CLAIMED", "LOCKED", "REDEEMED"), store.ledger(coupon));
    }

    /**
     * Fails if expiry is judged by the caller's message rather than the stored
     * date. The store answers from the row.
     */
    @Test
    void expiryIsReadFromTheStoredDate() {
        long coupon = store.insert("subject-1", templateId, "claim-1");

        assertFalse(store.isExpired(coupon, Instant.parse("2026-06-01T00:00:00Z")));
        assertTrue(store.isExpired(coupon, Instant.parse("2027-06-01T00:00:00Z")));
    }

    /**
     * Fails if a replayed refund event issues a second replacement. The
     * compensation's primary key is the refund and instance.
     */
    @Test
    void aReplayedRefundCompensationIssuesOneReplacement() {
        long coupon = store.insert("subject-1", templateId, "claim-1");
        store.lock(coupon, 5001L, "op-1");
        store.redeem(coupon, 5001L);

        service.compensateRefund(9001L, "refund-op", coupon);
        service.compensateRefund(9001L, "refund-op", coupon);

        assertEquals(2, store.countForSubject("subject-1", templateId),
                "the original plus exactly one replacement");
    }

    /**
     * Fails if a template whose frozen rule forbids compensation still issues a
     * replacement.
     */
    @Test
    void aTemplateWithoutTheRuleIssuesNoReplacement() {
        long noRule = store.insertTemplate("不可补", 500L, 1, 3,
                Instant.parse("2026-01-01T00:00:00Z"), Instant.parse("2027-01-01T00:00:00Z"), false);
        long coupon = store.insert("subject-2", noRule, "claim-1");
        store.lock(coupon, 7001L, "op-1");
        store.redeem(coupon, 7001L);

        service.compensateRefund(9002L, "refund-op", coupon);

        assertEquals(1, store.countForSubject("subject-2", noRule), "no replacement");
    }

    /**
     * Fails if a frozen rule that allows compensation is ignored because the
     * template was later changed to disallow it.
     */
    @Test
    void aFrozenRuleCanAllowCompensationAfterTheTemplateChanges() {
        long coupon = store.insert("subject-3", templateId, "claim-1");
        store.lock(coupon, 7002L, "op-1");
        store.redeem(coupon, 7002L);
        execute("UPDATE coupon_template SET compensable = FALSE WHERE id = " + templateId);

        service.compensateRefund(9003L, "refund-op", coupon, true);

        assertEquals(2, store.countForSubject("subject-3", templateId),
                "the frozen rule issues the replacement");
        assertEquals("ISSUED",
                store.compensationStatus(9003L, coupon).orElse(""));
    }

    /**
     * Fails if a frozen rule that disallows compensation is ignored because the
     * template currently allows it, or if the disallowed outcome is not recorded.
     */
    @Test
    void aFrozenRuleCanDisallowCompensationAndRecordsTheOutcome() {
        long coupon = store.insert("subject-4", templateId, "claim-1");
        store.lock(coupon, 7003L, "op-1");
        store.redeem(coupon, 7003L);

        service.compensateRefund(9004L, "refund-op", coupon, false);

        assertEquals(1, store.countForSubject("subject-4", templateId),
                "the disallowed rule replaces nothing");
        assertEquals("NOT_ALLOWED",
                store.compensationStatus(9004L, coupon).orElse(""));
    }

    // ---- helpers ----

    private static void execute(String sql) {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            statement.execute(sql);
        } catch (SQLException e) {
            throw new IllegalStateException(e);
        }
    }

    private static void apply(String resource) throws IOException, SQLException {
        String sql;
        try (InputStream in = CouponPersistenceTest.class.getClassLoader().getResourceAsStream(resource)) {
            assertTrue(in != null, resource + " must be on the test classpath");
            sql = new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String part : splitStatements(sql)) {
                statement.execute(part);
            }
        }
    }

    /** Splits on {@code ;} without breaking on one inside a literal or comment. */
    static List<String> splitStatements(String sql) {
        List<String> statements = new ArrayList<>();
        StringBuilder current = new StringBuilder();
        boolean inString = false;
        boolean inLineComment = false;
        for (int i = 0; i < sql.length(); i++) {
            char c = sql.charAt(i);
            if (inLineComment) {
                if (c == '\n') {
                    inLineComment = false;
                    current.append(c);
                }
                continue;
            }
            if (!inString && c == '-' && i + 1 < sql.length() && sql.charAt(i + 1) == '-') {
                inLineComment = true;
                i++;
                continue;
            }
            if (c == '\'') {
                if (inString && i + 1 < sql.length() && sql.charAt(i + 1) == '\'') {
                    current.append("''");
                    i++;
                    continue;
                }
                inString = !inString;
            }
            if (c == ';' && !inString) {
                if (!current.toString().isBlank()) {
                    statements.add(current.toString());
                }
                current.setLength(0);
                continue;
            }
            current.append(c);
        }
        if (!current.toString().isBlank()) {
            statements.add(current.toString());
        }
        return statements;
    }
}
