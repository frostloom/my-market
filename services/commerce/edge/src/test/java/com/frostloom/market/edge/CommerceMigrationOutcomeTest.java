package com.frostloom.market.edge;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotEquals;

import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;

/**
 * A migration run that cannot reach the database must say so.
 *
 * <p>Found in the Kind smoke test: the migration Job's Service pointed at a
 * MySQL that does not exist in that cluster, so every connect attempt threw
 * {@code CommunicationsException}. {@code validate()} caught that exception as
 * a checksum mismatch, the entry point printed "a migration changed after it
 * was applied", and the Job failed with a message that sends an operator to
 * look at the migration files — which are fine.
 *
 * <p>Flyway's validate and a broken connection are different answers to
 * different questions, and the entry point's whole job is to tell them apart:
 * one means "do not touch this schema", the other means "try again when the
 * database is back".
 */
class CommerceMigrationOutcomeTest {

    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    static {
        MYSQL.start();
    }

    /** Fails if an unreachable database is reported as a checksum mismatch. */
    @Test
    void anUnreachableDatabaseIsNotAChecksumMismatch() {
        CommerceMigration migration = new CommerceMigration(
                "jdbc:mysql://127.0.0.1:1/commerce", "commerce", "commerce");

        assertEquals(CommerceMigration.Outcome.UNAVAILABLE, migration.validate(),
                "a refused connection is not a changed migration");
    }

    /** Fails if a real checksum mismatch stops being reported as one. */
    @Test
    void aRealMismatchIsStillAMismatch() throws Exception {
        String database = freshDatabase();
        CommerceMigration migration = new CommerceMigration(
                MYSQL.getJdbcUrl().replace("/commerce", "/" + database),
                MYSQL.getUsername(), MYSQL.getPassword());
        migration.migrate();
        try (var connection = java.sql.DriverManager.getConnection(
                        MYSQL.getJdbcUrl().replace("/commerce", "/" + database),
                        MYSQL.getUsername(), MYSQL.getPassword());
                var statement = connection.createStatement()) {
            statement.execute("UPDATE flyway_schema_history_core SET checksum = checksum + 1"
                    + " WHERE version = '1' AND success = TRUE");
        }

        assertEquals(CommerceMigration.Outcome.CHECKSUM_MISMATCH, migration.validate());
        assertNotEquals(CommerceMigration.Outcome.UNAVAILABLE, migration.validate());
    }

    /** Fails if a healthy database with nothing applied is reported as broken. */
    @Test
    void aReachableFreshDatabaseIsValid() throws Exception {
        String database = freshDatabase();
        CommerceMigration migration = new CommerceMigration(
                MYSQL.getJdbcUrl().replace("/commerce", "/" + database),
                MYSQL.getUsername(), MYSQL.getPassword());

        assertEquals(CommerceMigration.Outcome.VALID, migration.validate());
    }

    /**
     * A database of this test's own, created and granted from root.
     *
     * <p>The container's {@code commerce} account is granted only the database
     * the container created, so creating a second one as that account is
     * refused. Root creates it and grants it to the account the migration runs
     * as, which is what a deployment's DBA would do.
     */
    private static String freshDatabase() throws Exception {
        String name = "commerce_" + System.nanoTime();
        try (var connection = java.sql.DriverManager.getConnection(
                        MYSQL.getJdbcUrl().replace("/commerce", "/mysql"),
                        "root", MYSQL.getPassword());
                var statement = connection.createStatement()) {
            statement.execute("CREATE DATABASE `" + name + "`"
                    + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci");
            statement.execute("GRANT ALL PRIVILEGES ON `" + name + "`.* TO '"
                    + MYSQL.getUsername() + "'@'%'");
        }
        return name;
    }
}
