package com.frostloom.market.marketing;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Instant;
import java.util.List;
import java.util.concurrent.atomic.AtomicInteger;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The buyer's view of the coupon ledger, against a real MySQL.
 *
 * <p>{@link CouponLedgerService} answers "may this coupon move"; this read port
 * answers "what may I claim, and what do I hold". Both read the same tables, and
 * the questions the page asks are SQL facts the service cannot answer without a
 * query: how much budget a template has left, whether the subject is at the
 * per-subject limit, and whether an AVAILABLE row has quietly gone past its
 * validity.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class CouponWelfarePersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcCouponStore store;
    private static JdbcCouponWelfare welfare;

    private static final Instant FROM = Instant.parse("2026-01-01T00:00:00Z");
    private static final Instant UNTIL = Instant.parse("2027-01-01T00:00:00Z");
    private static final Instant DURING = Instant.parse("2026-06-01T00:00:00Z");
    private static final Instant AFTER = Instant.parse("2027-06-01T00:00:00Z");

    /** One subject per test: the container is shared, so claims must not leak between tests. */
    private static final AtomicInteger SUBJECTS = new AtomicInteger();

    @BeforeAll
    static void setUp() throws Exception {
        apply("db/migration/V1__account_merchant.sql");
        apply("db/migration/V2__catalog_pricing.sql");
        apply("db/migration/V3__coupons_welfare.sql");
        store = new JdbcCouponStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        welfare = new JdbcCouponWelfare(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    @AfterAll
    static void tearDown() {
        store.close();
    }

    private String subject;
    private long templateId;
    private long limitedTemplateId;

    @BeforeEach
    void seed() {
        subject = "welfare-subject-" + SUBJECTS.incrementAndGet();
        templateId = store.insertTemplate("满 100 减 10", 1000L, 5, 100, FROM, UNTIL, false);
        limitedTemplateId = store.insertTemplate("新客券", 500L, 1, 100, FROM, UNTIL, true);
    }

    /**
     * Fails if a template the buyer never claimed is hidden from them. The
     * welfare page is where a claim starts; a list that only showed held
     * coupons would leave the buyer with no way to acquire one.
     */
    @Test
    void anUnclaimedTemplateIsOffered() {
        CouponWelfare.Offer offer = offer(templateId, DURING);

        assertEquals("满 100 减 10", offer.title());
        assertEquals(1000L, offer.discountCents());
        assertTrue(offer.claimable(), "a template with budget left must be claimable");
        assertFalse(offer.claimedBySubject());
    }

    /**
     * Fails if a template the buyer already holds still reads as claimable.
     * The page would offer a claim the ledger refuses, which reads as a bug in
     * the buyer's account rather than a rule.
     */
    @Test
    void aHeldTemplateIsNotClaimableAgain() {
        store.insert(subject, limitedTemplateId, "claim-1");

        CouponWelfare.Offer offer = offer(limitedTemplateId, DURING);

        assertTrue(offer.claimedBySubject());
        assertFalse(offer.claimable(), "the per-subject limit is one and the buyer holds one");
    }

    /**
     * Fails if a template outside its validity window is offered. Claiming it
     * would be refused by the ledger's expiry check, so offering it is a button
     * that cannot work.
     */
    @Test
    void aTemplateOutsideItsWindowIsNotClaimable() {
        assertFalse(offer(templateId, AFTER).claimable(), "the template's validity ended before the read");
    }

    /**
     * Fails if the buyer's own list loses the instance id. Checkout locks
     * coupons by instance id; a page that only knew template ids could not name
     * the coupon it is paying with.
     */
    @Test
    void anOwnedCouponCarriesItsInstanceId() {
        long instanceId = store.insert(subject, templateId, "claim-1");

        List<CouponWelfare.Owned> owned = welfare.ownedBy(subject, DURING);

        assertEquals(1, owned.size());
        assertEquals(instanceId, owned.get(0).instanceId());
        assertEquals(templateId, owned.get(0).templateId());
        assertEquals("AVAILABLE", owned.get(0).status());
        assertEquals(1000L, owned.get(0).discountCents());
        assertEquals("满 100 减 10", owned.get(0).title());
    }

    /**
     * Fails if another buyer's coupon appears in this buyer's list. The subject
     * is the only filter that makes the list theirs.
     */
    @Test
    void anotherBuyersCouponIsNotListed() {
        store.insert(subject + "-other", templateId, "claim-2");

        assertTrue(welfare.ownedBy(subject, DURING).isEmpty());
    }

    /**
     * Fails if an AVAILABLE coupon past its expiry still reads AVAILABLE. The
     * status column is only rewritten when something reads the clock, so a page
     * that trusted it would show a coupon the checkout then refuses.
     */
    @Test
    void anAvailableCouponPastItsExpiryReadsExpired() {
        long instanceId = store.insert(subject, templateId, "claim-1");

        CouponWelfare.Owned owned = welfare.ownedBy(subject, AFTER).stream()
                .filter(o -> o.instanceId() == instanceId).findFirst().orElseThrow();

        assertEquals("EXPIRED", owned.status());
    }

    /** The read must not rewrite the row: the status column is the ledger's, not a view's. */
    @Test
    void readingDoesNotChangeTheStoredStatus() {
        long instanceId = store.insert(subject, templateId, "claim-1");

        welfare.ownedBy(subject, AFTER);

        assertEquals("AVAILABLE", store.find(instanceId).orElseThrow().status());
    }

    /**
     * Fails if a locked or redeemed coupon reads as available to the page. A
     * coupon in another order's basket is not the buyer's to spend again.
     */
    @Test
    void aLockedCouponIsNotOfferedAsAvailable() {
        long instanceId = store.insert(subject, templateId, "claim-1");
        store.lock(instanceId, 5001L, "checkout-op");

        CouponWelfare.Owned owned = welfare.ownedBy(subject, DURING).stream()
                .filter(o -> o.instanceId() == instanceId).findFirst().orElseThrow();

        assertEquals("LOCKED", owned.status());
    }

    private CouponWelfare.Offer offer(long templateId, Instant now) {
        return welfare.offers(subject, now).stream()
                .filter(o -> o.templateId() == templateId).findFirst().orElseThrow();
    }

    private static void apply(String resource) throws IOException, SQLException {
        String sql;
        try (InputStream in = CouponWelfarePersistenceTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            if (in == null) {
                throw new IllegalStateException("missing migration " + resource);
            }
            sql = new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
        try (Connection connection = DriverManager.getConnection(MYSQL.getJdbcUrl(),
                MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            // The same splitter the ledger's own persistence test uses: a naive
            // split on ';' cuts a migration's line comments and inline COMMENT
            // literals in half, and the schema then fails to apply.
            for (String piece : CouponPersistenceTest.splitStatements(sql)) {
                statement.execute(piece);
            }
        }
    }
}
