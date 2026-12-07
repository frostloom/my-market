package com.frostloom.market.trade.checkout;

import static org.junit.jupiter.api.Assertions.assertEquals;

import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.OptionalLong;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The buyer's beneficiary workspace, read from Commerce Core's authority.
 *
 * <p>Trade holds a read-only grant on {@code ai_workspace_membership} and never
 * writes it; the edge process owns the account. The lookup is keyed on the
 * verified subject and answers empty when the buyer has no workspace, so an AI
 * line is refused rather than credited to a guessed tenant.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class JdbcBeneficiaryWorkspaceReaderTest {

    private static final String SUBJECT = "9f2c1e40-6a3b-4d55-9d8e-0b7f1c2a4e11";

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcBeneficiaryWorkspaceReader reader;

    @BeforeAll
    static void migrateOnce() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            statement.execute(read("db/migration/V6__ai_workspace_membership.sql"));
        }
        reader = new JdbcBeneficiaryWorkspaceReader(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    /**
     * Fails if the reader returns a workspace for a subject with none. A plain
     * customer buying physical goods needs no workspace, and a made-up id would
     * credit whichever tenant it named.
     */
    @Test
    void aSubjectWithNoWorkspaceGetsEmpty() {
        assertEquals(OptionalLong.empty(), reader.workspaceFor("no-workspace-" + SUBJECT));
    }

    /**
     * Fails if the reader answers with anything but the subject's default
     * workspace. A buyer who chose their organisation workspace must not be
     * credited to their personal one.
     */
    @Test
    void theDefaultWorkspaceIsWhatAGrantNames() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            statement.execute("INSERT INTO ai_workspace_membership"
                    + " (subject_id, workspace_id, workspace_kind, is_default) VALUES"
                    + " ('" + SUBJECT + "', 9101, 'PERSONAL', FALSE),"
                    + " ('" + SUBJECT + "', 9102, 'ORGANIZATION', TRUE)");
        }

        assertEquals(OptionalLong.of(9102L), reader.workspaceFor(SUBJECT));
    }

    /**
     * Fails if a blank subject is queried. A blank subject is not an identity;
     * asking the database about one is a query whose answer can only be a
     * tenant nobody owns. The datasource here refuses to open a connection, so
     * this test passes only if no query is attempted at all.
     */
    @Test
    void aBlankSubjectIsAnsweredWithoutQuerying() {
        JdbcBeneficiaryWorkspaceReader offline = new JdbcBeneficiaryWorkspaceReader(
                new javax.sql.DataSource() {
                    @Override
                    public Connection getConnection() throws SQLException {
                        throw new SQLException("the reader queried a blank subject");
                    }

                    @Override
                    public Connection getConnection(String username, String password)
                            throws SQLException {
                        throw new SQLException("the reader queried a blank subject");
                    }

                    @Override
                    public java.io.PrintWriter getLogWriter() {
                        return null;
                    }

                    @Override
                    public void setLogWriter(java.io.PrintWriter out) {
                    }

                    @Override
                    public void setLoginTimeout(int seconds) {
                    }

                    @Override
                    public int getLoginTimeout() {
                        return 0;
                    }

                    @Override
                    public java.util.logging.Logger getParentLogger() {
                        return java.util.logging.Logger.getGlobal();
                    }

                    @Override
                    public <T> T unwrap(Class<T> iface) throws SQLException {
                        throw new SQLException("not a wrapper");
                    }

                    @Override
                    public boolean isWrapperFor(Class<?> iface) {
                        return false;
                    }
                });

        assertEquals(OptionalLong.empty(), offline.workspaceFor(" "));
        assertEquals(OptionalLong.empty(), offline.workspaceFor(null));
    }

    // ---- helpers ----

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    private static String read(String resource) throws IOException {
        try (InputStream in = JdbcBeneficiaryWorkspaceReaderTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            if (in == null) {
                throw new IOException("missing resource " + resource);
            }
            return new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
    }
}
