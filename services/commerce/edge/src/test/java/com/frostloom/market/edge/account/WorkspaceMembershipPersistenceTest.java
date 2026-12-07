package com.frostloom.market.edge.account;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.List;
import java.util.OptionalLong;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The AI workspace a buyer's entitlement is granted to, against a real MySQL.
 *
 * <p>Trade reads this table under its cross-authority read grant; it never
 * writes it. The properties pinned here are the ones a wrong grant would break:
 * a lookup answers only for the subject it was asked about, the default
 * workspace is the one a grant names, and two defaults cannot exist for one
 * subject because a purchase would then credit whichever row was read first.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class WorkspaceMembershipPersistenceTest {

    private static final String SUBJECT = "9f2c1e40-6a3b-4d55-9d8e-0b7f1c2a4e11";

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcWorkspaceMembershipStore store;

    @BeforeAll
    static void migrateOnce() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            statement.execute(read("db/migration/V6__ai_workspace_membership.sql"));
        }
        store = new JdbcWorkspaceMembershipStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    /**
     * Fails if the lookup returns a workspace for a subject that has none. The
     * caller is often holding a verified subject and a workspace id from a
     * request body; only the verified subject may decide what comes back.
     */
    @Test
    void aSubjectWithNoWorkspaceGetsNone() {
        assertEquals(OptionalLong.empty(), store.defaultWorkspaceFor("someone-else"));
    }

    /**
     * Fails if the default flag is ignored and the first row read wins. A
     * buyer who chose their organisation workspace must not be credited to
     * their personal one.
     */
    @Test
    void theDefaultWorkspaceIsTheOneAGrantNames() {
        store.add(SUBJECT, 9101L, "PERSONAL", false);
        store.add(SUBJECT, 9102L, "ORGANIZATION", true);

        assertEquals(OptionalLong.of(9102L), store.defaultWorkspaceFor(SUBJECT));
    }

    /**
     * Fails if a second default can be stored for one subject. Two candidates
     * would let the same purchase credit whichever row the database returned
     * first, and the ledger would record a grant the buyer did not choose.
     */
    @Test
    void aSecondDefaultForOneSubjectIsRefused() {
        String subject = "second-default-" + SUBJECT;
        store.add(subject, 9201L, "PERSONAL", true);

        assertThrows(IllegalStateException.class,
                () -> store.add(subject, 9202L, "ORGANIZATION", true));
        assertEquals(OptionalLong.of(9201L), store.defaultWorkspaceFor(subject),
                "the refused insert leaves the original default in place");
    }

    /**
     * Fails if a row with an unknown kind is accepted. The kind decides how a
     * grant is attributed, and an unrecognised one would be neither personal
     * nor organisational.
     */
    @Test
    void anUnknownWorkspaceKindIsRefused() {
        assertThrows(IllegalArgumentException.class,
                () -> store.add("bad-kind-" + SUBJECT, 9301L, "TEAM", true));
    }

    // ---- helpers ----

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    private static String read(String resource) throws IOException {
        try (InputStream in = WorkspaceMembershipPersistenceTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            if (in == null) {
                throw new IOException("missing resource " + resource);
            }
            return new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
    }
}
