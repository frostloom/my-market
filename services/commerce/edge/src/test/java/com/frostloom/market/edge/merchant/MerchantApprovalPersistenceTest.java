package com.frostloom.market.edge.merchant;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.merchant.ApprovedMerchant;
import com.frostloom.market.merchant.ApplicationStatus;
import com.frostloom.market.merchant.MerchantApplication;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.Optional;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Approval against a real MySQL: the status flips, and the shop the applicant
 * will actually sell from is provisioned in the same transaction.
 *
 * <p>The status flip alone is not an approval. Drafting a product checks
 * {@code shop_membership}, so an approved application that minted no merchant,
 * shop or membership leaves the new merchant with a shop id nothing recognises
 * — every product command would then be refused. These tests pin the rows, not
 * the status.
 *
 * <p>The transition is conditional on the version and the current status. Two
 * reviewers on one screen, or a second click on an already-approved
 * application, must match no row and write nothing: a merchant and a shop are
 * exactly the rows a double approval would duplicate.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class MerchantApprovalPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcMerchantApplicationRepository applications;

    @BeforeAll
    static void migrate() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            for (String sql : split(read("db/migration/V1__account_merchant.sql"))) {
                statement.execute(sql);
            }
        }
        applications = new JdbcMerchantApplicationRepository(MYSQL.getJdbcUrl(),
                MYSQL.getUsername(), MYSQL.getPassword());
    }

    @AfterAll
    static void tearDown() {
        applications.close();
    }

    /**
     * Fails if approval writes the status and nothing else. The applicant must
     * end up able to act in the shop that was minted for them.
     */
    @Test
    void approvalMintsTheMerchantTheShopAndTheOwnersMembership() throws SQLException {
        long applicationId = pending("approve-1", "林记百货");

        ApprovedMerchant approved = applications.approve(applicationId, 1L).orElseThrow();

        assertTrue(approved.merchantId() > 0, "approval mints a merchant");
        assertTrue(approved.shopId() > 0, "approval mints a shop");
        assertEquals("APPROVED", status(applicationId));
        assertEquals(2L, version(applicationId), "the transition bumps the version");

        assertEquals("approve-1", column("merchant", approved.merchantId(), "subject_id"));
        assertEquals("林记百货", column("merchant", approved.merchantId(), "name"));
        assertEquals(approved.merchantId(), number("shop", approved.shopId(), "merchant_id"));
        assertEquals("林记百货", column("shop", approved.shopId(), "name"));

        // The membership is what makes the merchant's next command allowed.
        assertEquals("OWNER", membershipRole("approve-1", approved.shopId()));
    }

    /**
     * Fails if a stale reviewer can approve. The row is still at the version
     * the first reviewer read, so the second must match no row — and must not
     * mint a second merchant.
     */
    @Test
    void aStaleVersionWritesNothing() throws SQLException {
        long applicationId = pending("approve-2", "二店");
        applications.approve(applicationId, 1L).orElseThrow();

        assertTrue(applications.approve(applicationId, 1L).isEmpty(),
                "the row has moved past the version the reviewer saw");
        assertEquals(1, count("merchant", "subject_id", "approve-2"),
                "a refused approval must not mint a second merchant");
        assertEquals(1, count("shop", "name", "二店"));
    }

    /**
     * Fails if an approved application can be approved again. The status is
     * part of the condition, not a check after it: a redelivered request must
     * not open a second shop.
     */
    @Test
    void anAlreadyApprovedApplicationCannotBeApprovedAgain() throws SQLException {
        long applicationId = pending("approve-3", "三店");
        ApprovedMerchant first = applications.approve(applicationId, 1L).orElseThrow();

        assertTrue(applications.approve(applicationId, 2L).isEmpty(),
                "the version matches but the status does not");
        assertEquals(1, count("merchant", "subject_id", "approve-3"));
        assertEquals(1, count("shop", "name", "三店"));
        assertEquals(first.shopId(), number("shop", first.shopId(), "id"));
    }

    /** Fails if an unknown id is treated as an approval that wrote nothing. */
    @Test
    void anUnknownApplicationApprovesNothing() {
        assertEquals(Optional.empty(), applications.approve(9_999_999L, 1L));
    }

    /** Fails if the operator's queue cannot be read: an approval flow with no list is a typed id. */
    @Test
    void thePendingQueueListsWhatIsWaiting() throws SQLException {
        long waiting = pending("approve-4", "四店");
        long done = pending("approve-5", "五店");
        applications.approve(done, 1L).orElseThrow();

        var pending = applications.findAllPending();

        assertTrue(pending.stream().anyMatch(a -> a.id() == waiting),
                "a waiting application must be in the queue");
        assertTrue(pending.stream().noneMatch(a -> a.id() == done),
                "an approved application is not waiting");
        assertTrue(pending.stream().allMatch(a -> a.status() == ApplicationStatus.PENDING));
    }

    /**
     * Fails if rejection is not a real conditional write.
     *
     * <p>The status is part of the WHERE clause, exactly as in approval, so a
     * stale reviewer or a second click writes nothing. And rejection must mint
     * nothing: a refused application that still created a merchant would be an
     * approval with a REJECTED label.
     */
    @Test
    void rejectionIsConditionalAndMintsNothing() throws SQLException {
        long applicationId = pending("reject-1", "六店");

        assertTrue(applications.reject(applicationId, 1L), "a pending row at the read version moves");
        assertEquals("REJECTED", status(applicationId));
        assertEquals(2L, version(applicationId), "the transition bumps the version");
        assertEquals(0, count("merchant", "subject_id", "reject-1"),
                "a rejected application must not mint a merchant");
        assertEquals(0, count("shop", "name", "六店"));

        assertTrue(!applications.reject(applicationId, 1L),
                "the row has moved past the version the reviewer saw");
        assertTrue(!applications.reject(applicationId, 2L),
                "the version matches but the status does not");
        assertEquals("REJECTED", status(applicationId), "a refused rejection changes nothing");
    }

    /**
     * Fails if a rejected application still occupies the applicant's pending
     * slot. That is the whole point of the rejection: the subject applies again.
     */
    @Test
    void aRejectedApplicationFreesTheSubjectsPendingSlot() throws SQLException {
        long applicationId = pending("reject-2", "七店");

        applications.reject(applicationId, 1L);

        assertTrue(applications.findPendingForSubject("reject-2").isEmpty(),
                "a rejected application is no longer pending");
        long corrected = pending("reject-2", "七店（改正）");
        assertTrue(corrected != applicationId);
        assertEquals(2, count("merchant_application", "subject_id", "reject-2"),
                "the rejected row is kept as the record of the decision");
    }

    /**
     * Fails if the applicant's status read is "the oldest row" or "the pending
     * row". A subject who was rejected and resubmitted holds two rows, and the
     * console must show the one that is waiting — not the rejected one it was
     * told about before.
     */
    @Test
    void theLatestApplicationIsTheNewestRowNotTheOldest() throws SQLException {
        long rejected = pending("status-1", "八店");
        applications.reject(rejected, 1L);
        long resubmitted = pending("status-1", "八店（改正）");

        assertEquals(resubmitted, applications.findLatestForSubject("status-1").orElseThrow().id());
        assertEquals(ApplicationStatus.PENDING,
                applications.findLatestForSubject("status-1").orElseThrow().status());
    }

    /**
     * Fails if a decided application disappears from the applicant's read. The
     * approved row is the answer "your shop exists"; a read that only saw
     * pending rows would send the merchant back to the application form.
     */
    @Test
    void anApprovedApplicationIsStillTheApplicantsLatest() {
        long applicationId = pending("status-2", "九店");
        applications.approve(applicationId, 1L).orElseThrow();

        MerchantApplication latest = applications.findLatestForSubject("status-2").orElseThrow();
        assertEquals(ApplicationStatus.APPROVED, latest.status());
        assertEquals(2L, latest.version());
    }

    /** Fails if one subject's read answers for another. */
    @Test
    void theReadIsScopedToTheSubject() {
        pending("status-3", "十店");

        assertTrue(applications.findLatestForSubject("status-4").isEmpty());
    }

    private static long pending(String subject, String shopName) {
        return applications.save(new MerchantApplication(0L, subject, shopName, "13800000000",
                ApplicationStatus.PENDING, 1L)).id();
    }

    private String status(long applicationId) {
        return applications.findById(applicationId).orElseThrow().status().name();
    }

    private long version(long applicationId) {
        return applications.findById(applicationId).orElseThrow().version();
    }

    private static String column(String table, long id, String column) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery(
                        "SELECT " + column + " FROM " + table + " WHERE id = " + id)) {
            rs.next();
            return rs.getString(1);
        }
    }

    private static long number(String table, long id, String column) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery(
                        "SELECT " + column + " FROM " + table + " WHERE id = " + id)) {
            rs.next();
            return rs.getLong(1);
        }
    }

    private static String membershipRole(String subjectId, long shopId) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery("SELECT role FROM shop_membership WHERE subject_id = '"
                        + subjectId + "' AND shop_id = " + shopId)) {
            rs.next();
            return rs.getString(1);
        }
    }

    private static int count(String table, String column, String value) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery(
                        "SELECT COUNT(*) FROM " + table + " WHERE " + column + " = '" + value + "'")) {
            rs.next();
            return rs.getInt(1);
        }
    }

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    private static String read(String resource) throws IOException {
        try (InputStream in = MerchantApprovalPersistenceTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            if (in == null) {
                throw new IllegalStateException("missing migration " + resource);
            }
            return new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
    }

    /** Splits on {@code ;} without breaking on one inside a literal or a line comment. */
    private static java.util.List<String> split(String sql) {
        java.util.List<String> statements = new java.util.ArrayList<>();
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
