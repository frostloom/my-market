package com.frostloom.market.edge;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.List;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Flyway applies the migrations, once each, in version order.
 *
 * <p>The shell applier that preceded this could not checksum a migration, so a
 * migration edited after it had run was silently accepted on the next deploy.
 * Flyway's history table records the checksum, which is what makes "this file
 * changed after it was applied" a failure instead of a no-op.
 *
 * <p>Each test migrates its own database. The counts are the assertion, so a
 * test that reused another's schema would be asserting about the other test's
 * run.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class CommerceMigrationTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    /**
     * Fails if the applier does not record what it applied. Without a history
     * table a second run re-applies every file, and the first CREATE TABLE in
     * the sequence fails.
     */
    @Test
    void theMigrationsAreAppliedOnceAndRecorded() throws Exception {
        CommerceMigration migration = migrationFor(freshDatabase());

        int first = migration.migrate();
        int second = migration.migrate();

        assertTrue(first > 0, "the first run applies every migration");
        assertEquals(0, second, "the second run applies nothing: the history says so");
    }

    /**
     * Fails if a migration is applied out of order. Core and trade both number
     * their files from V1, so a version-only key would let core's V1 hide
     * trade's; the applied set must contain every file of both modules.
     */
    @Test
    void bothModulesTablesExistAfterMigration() throws Exception {
        String database = freshDatabase();
        migrationFor(database).migrate();

        List<String> tables = tableNames(database);
        assertTrue(tables.containsAll(List.of(
                        "coupon_instance", "conversation", "ai_workspace_membership",
                        "checkout", "checkout_coupon", "inventory_ledger", "fulfillment_task")),
                "missing tables: " + tables);
    }

    /**
     * Fails if a migration that was applied is then edited. Flyway compares the
     * checksum it recorded with the file's; a mismatch is a validation failure,
     * not a silent re-apply. This is the property the shell applier lacked.
     */
    @Test
    void anEditedMigrationFailsValidation() throws Exception {
        String database = freshDatabase();
        CommerceMigration migration = migrationFor(database);
        migration.migrate();
        // Simulate a migration edited after it ran by rewriting the recorded
        // checksum of one row in one module's history.
        execute(database, "UPDATE flyway_schema_history_core SET checksum = checksum + 1"
                + " WHERE version = '1' AND success = TRUE");

        assertEquals(CommerceMigration.Outcome.CHECKSUM_MISMATCH, migration.validate());
    }

    /**
     * Fails if validation is run before the schema has ever been migrated.
     *
     * <p>Flyway's validate treats a pending migration as a failure — that is
     * correct after a deploy has started, and wrong before the first one. The
     * deployment entry point validates first and stops on a mismatch, so a
     * fresh database would report CHECKSUM_MISMATCH and never get a schema.
     * The other tests call migrate() directly and cannot see this ordering.
     */
    @Test
    void aFreshDatabaseValidatesBeforeAnyMigrationHasRun() throws Exception {
        String database = freshDatabase();

        assertEquals(CommerceMigration.Outcome.VALID, migrationFor(database).validate(),
                "a database with nothing applied has nothing to mismatch");
    }

    // ---- helpers ----

    /**
     * A database of this test's own, so its counts describe its own run.
     *
     * <p>The container's {@code commerce} account is granted only the database
     * the container created; a second one is created and granted from the
     * root account, which the container's test setup exposes.
     */
    private static String freshDatabase() throws SQLException {
        String name = "commerce_" + System.nanoTime();
        try (Connection root = rootConnection(); Statement statement = root.createStatement()) {
            statement.execute("CREATE DATABASE `" + name + "`"
                    + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci");
            statement.execute("GRANT ALL PRIVILEGES ON `" + name + "`.* TO '"
                    + MYSQL.getUsername() + "'@'%'");
        }
        return name;
    }

    private static Connection rootConnection() throws SQLException {
        // Testcontainers starts MySQL with a root account whose password is the
        // same as the test user's by default.
        return DriverManager.getConnection(
                MYSQL.getJdbcUrl().replace("/commerce", "/mysql"), "root", MYSQL.getPassword());
    }

    private static CommerceMigration migrationFor(String database) {
        return new CommerceMigration(MYSQL.getJdbcUrl().replace("/commerce", "/" + database),
                MYSQL.getUsername(), MYSQL.getPassword());
    }

    private static Connection open(String database) throws SQLException {
        String url = database.isEmpty()
                ? MYSQL.getJdbcUrl()
                : MYSQL.getJdbcUrl().replace("/commerce", "/" + database);
        return DriverManager.getConnection(url, MYSQL.getUsername(), MYSQL.getPassword());
    }

    private static void execute(String database, String sql) throws SQLException {
        try (Connection connection = open(database); Statement statement = connection.createStatement()) {
            statement.execute(sql);
        }
    }

    private static List<String> tableNames(String database) throws SQLException {
        List<String> names = new ArrayList<>();
        try (Connection connection = open(database); Statement statement = connection.createStatement();
                ResultSet rows = statement.executeQuery(
                        "SELECT table_name FROM information_schema.tables"
                                + " WHERE table_schema = '" + database + "'")) {
            while (rows.next()) {
                names.add(rows.getString(1));
            }
        }
        return names;
    }
}
