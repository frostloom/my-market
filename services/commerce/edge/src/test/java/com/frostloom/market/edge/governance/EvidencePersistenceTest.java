package com.frostloom.market.edge.governance;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.List;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Evidence capture against MySQL.
 *
 * <p>The reference is what the adjudicator judges, so the store must refuse a
 * version that is not the stored one rather than silently reading the live row:
 * a report naming v2 of a review that is now v3 is a report about v2, and
 * judging v3 would judge text nobody reported.
 *
 * <p>A message has no version — its body is immutable once sent — so any
 * version other than 1 is a reference to content that never existed.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class EvidencePersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcEvidenceStore evidence;

    @BeforeAll
    static void migrate() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            for (String sql : statements("db/migration/V4__review_messaging_governance.sql")) {
                statement.execute(sql);
            }
            statement.execute("INSERT INTO review (id, subject_id, order_id, line_id, shop_id,"
                    + " rating, text, verified_purchase, status, command_key, version)"
                    + " VALUES (9001, 'buyer-1', 1, 2, 3, 5, '很好', 1, 'PUBLISHED', 'cmd-1', 3)");
            statement.execute("INSERT INTO conversation (id, initiator_subject_id, context_kind,"
                    + " context_ref, shop_id, status, command_key)"
                    + " VALUES (1, 'buyer-1', 'ORDER', 5, 3, 'ACTIVE', 'open-1')");
            statement.execute("INSERT INTO conversation_message (id, conversation_id, sequence_no,"
                    + " sender_subject_id, client_message_id, body)"
                    + " VALUES (77, 1, 4, 'buyer-1', 'send-1', '你好')");
        }
        evidence = new JdbcEvidenceStore(dataSource());
    }

    /**
     * Fails if the captured reference is not the version the reporter saw. The
     * adjudicator follows it to the exact text that was reported.
     */
    @Test
    void aReviewReferenceNamesTheReportedVersion() {
        assertEquals("review:9001:v3", evidence.snapshot("REVIEW", 9001L, 3L));
    }

    /**
     * Fails if a report about an older version is accepted. The review is at v3;
     * a report naming v2 is about text that is no longer stored, and capturing
     * it would make the adjudicator read different content.
     */
    @Test
    void aReviewThatHasMovedOnRefusesTheOlderVersion() {
        assertThrows(IllegalStateException.class,
                () -> evidence.snapshot("REVIEW", 9001L, 2L));
    }

    /** Fails if an unknown review answers with a reference to nothing. */
    @Test
    void anUnknownReviewIsRefused() {
        assertThrows(IllegalArgumentException.class,
                () -> evidence.snapshot("REVIEW", 999_999L, 1L));
    }

    /**
     * Fails if a message's reference does not name its durable sequence. The
     * sequence is the read order and what a cursor names; it is the only stable
     * address an immutable body has.
     */
    @Test
    void aMessageReferenceNamesItsSequence() {
        assertEquals("message:77:seq4", evidence.snapshot("MESSAGE", 77L, 1L));
    }

    /**
     * Fails if a message is accepted at a version it cannot have. The body never
     * changes, so v2 names content that was never stored.
     */
    @Test
    void aMessageHasExactlyOneVersion() {
        assertThrows(IllegalStateException.class,
                () -> evidence.snapshot("MESSAGE", 77L, 2L));
    }

    /** Fails if the report shop id is not derived from the target row. */
    @Test
    void shopIdComesFromTheReportedContent() {
        assertEquals(3L, evidence.shopIdFor("REVIEW", 9001L));
        assertEquals(3L, evidence.shopIdFor("MESSAGE", 77L));
        assertThrows(IllegalArgumentException.class,
                () -> evidence.shopIdFor("REVIEW", 999_999L));
    }

    /** Fails if an unknown target type is coerced into one of the two. */
    @Test
    void anUnknownTargetTypeIsRefused() {
        assertThrows(IllegalArgumentException.class,
                () -> evidence.snapshot("PRODUCT", 1L, 1L));
    }

    // ---- helpers ----

    private static String read(String resource) throws Exception {
        try (java.io.InputStream in = EvidencePersistenceTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            if (in == null) {
                throw new IllegalStateException("missing migration " + resource);
            }
            return new String(in.readAllBytes(), java.nio.charset.StandardCharsets.UTF_8);
        }
    }

    /** Splits on {@code ;} without breaking on one inside a literal or a line comment. */
    private static List<String> statements(String resource) throws Exception {
        String sql = read(resource);
        List<String> statements = new java.util.ArrayList<>();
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

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    private static javax.sql.DataSource dataSource() {
        org.springframework.jdbc.datasource.DriverManagerDataSource source =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }
}
