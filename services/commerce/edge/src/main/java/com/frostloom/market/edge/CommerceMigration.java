package com.frostloom.market.edge;

import java.util.List;
import javax.sql.DataSource;
import org.flywaydb.core.Flyway;
import org.flywaydb.core.api.FlywayException;
import org.flywaydb.core.api.output.MigrateResult;
import org.flywaydb.core.api.output.ValidateResult;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * Applies the commerce schema with Flyway.
 *
 * <p>Two modules number their migrations from V1 and share one database, so
 * each gets its own Flyway instance with its own history table. A version-only
 * key would let core's V1 hide trade's V1; a separate history per module keeps
 * "applied once" true for each.
 *
 * <p>Flyway is used instead of the shell applier because it records a checksum:
 * a migration edited after it ran is a validation failure, not a silent no-op.
 * That property is what {@link CommerceMigrationTest#anEditedMigrationFailsValidation}
 * pins.
 *
 * <p>Validation runs before migrate. A deployment whose history no longer
 * matches the files it shipped must not proceed to change the schema.
 */
public final class CommerceMigration {

    /** What validation decided. */
    public enum Outcome {
        /** Every applied migration matches its file. */
        VALID,
        /** A migration was edited after it ran, or the history is unreadable. */
        CHECKSUM_MISMATCH,
        /**
         * The database could not be reached, so nothing was decided.
         *
         * <p>Separate from {@link #CHECKSUM_MISMATCH} because the two send an
         * operator to different places: a mismatch means "do not touch this
         * schema", an unreachable database means "try again when it is back".
         * The Kind smoke found them collapsed: a Service pointing at a database
         * that did not exist produced "a migration changed after it was
         * applied", which is a false accusation against files that were fine.
         */
        UNAVAILABLE
    }

    /** One module's migrations and its history table. */
    private record Module(String location, String table) {
    }

    private static final List<Module> MODULES = List.of(
            new Module("classpath:db/migration/core", "flyway_schema_history_core"),
            new Module("classpath:db/migration/trade", "flyway_schema_history_trade"));

    private final String url;
    private final String username;
    private final String password;

    public CommerceMigration(String url, String username, String password) {
        this.url = url;
        this.username = username;
        this.password = password;
    }

    /**
     * Applies every module's migrations.
     *
     * <p>Returns how many were applied in total. A second run returns zero
     * because each history table already names every file.
     */
    public int migrate() {
        int applied = 0;
        for (Module module : MODULES) {
            MigrateResult result = flyway(module).migrate();
            applied += result.migrationsExecuted;
        }
        return applied;
    }

    /**
     * Checks the history against the files without changing anything.
     *
     * <p>A mismatch is reported rather than thrown: the caller decides whether
     * to stop. The mismatch case is the one the shell applier could not see.
     */
    public Outcome validate() {
        for (Module module : MODULES) {
            try {
                ValidateResult result = flyway(module).validateWithResult();
                if (!result.validationSuccessful) {
                    return Outcome.CHECKSUM_MISMATCH;
                }
            } catch (FlywayException mismatch) {
                // Flyway wraps both a checksum mismatch and a failed connection
                // in FlywayException. Telling them apart is the point: a
                // database that is not there says nothing about the files, and
                // reporting it as a mismatch would accuse the wrong thing.
                if (isConnectionFailure(mismatch)) {
                    return Outcome.UNAVAILABLE;
                }
                return Outcome.CHECKSUM_MISMATCH;
            }
        }
        return Outcome.VALID;
    }

    /**
     * Whether the failure chain reached the database at all.
     *
     * <p>Checked by walking the causes for the driver's connection exceptions
     * rather than by message text: messages are localised and versioned, the
     * exception types are not.
     */
    private static boolean isConnectionFailure(Throwable failure) {
        for (Throwable cause = failure; cause != null; cause = cause.getCause()) {
            if (cause instanceof java.sql.SQLException) {
                return true;
            }
            if (cause instanceof java.net.ConnectException
                    || cause instanceof java.net.UnknownHostException
                    || cause instanceof java.net.SocketTimeoutException) {
                return true;
            }
            if (cause.getCause() == cause) {
                break;
            }
        }
        return false;
    }

    private Flyway flyway(Module module) {
        return Flyway.configure()
                .dataSource(dataSource())
                .locations(module.location())
                .table(module.table())
                // The modules have no cross-module foreign keys, so their order
                // is free; each is applied as its own sequence. The first
                // module leaves the schema non-empty, and the second module's
                // history table does not exist yet — a baseline at version 0
                // creates it without claiming any of that module's migrations
                // were already applied.
                .baselineOnMigrate(true)
                .baselineVersion("0")
                .validateOnMigrate(false)
                // validate() runs before the first migrate, so on a fresh
                // database every file is "pending" — which validate reports as
                // a failure by default. Ignoring pending migrations leaves the
                // property this class exists for intact: an applied migration
                // whose file changed is still a mismatch, because it is no
                // longer pending. Without this the entry point refuses to
                // create the schema it was invoked to create.
                .ignoreMigrationPatterns("*:pending")
                .load();
    }

    private DataSource dataSource() {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    /**
     * The deployment entry point: validate, then migrate.
     *
     * <p>A checksum mismatch stops the run before any schema change. The
     * connection is the migration account's, not the application's: applying
     * DDL is a deployment act, and the service accounts hold no DDL grant.
     *
     * <p>Environment: {@code MIGRATION_DB_URL}, {@code MIGRATION_DB_USER},
     * {@code MIGRATION_DB_PASSWORD}.
     */
    public static void main(String[] args) {
        CommerceMigration migration = new CommerceMigration(
                require("MIGRATION_DB_URL"), require("MIGRATION_DB_USER"),
                System.getenv("MIGRATION_DB_PASSWORD"));
        Outcome outcome = migration.validate();
        if (outcome == Outcome.CHECKSUM_MISMATCH) {
            throw new IllegalStateException(
                    "a migration changed after it was applied; refusing to change the schema");
        }
        if (outcome == Outcome.UNAVAILABLE) {
            // A distinct message and a distinct exit path: this one is retried
            // by re-running the Job once the database is up, and nothing about
            // the schema was changed.
            throw new IllegalStateException(
                    "the migration database is unreachable; nothing was applied");
        }
        int applied = migration.migrate();
        System.out.println("commerce-migrate: " + applied + " migration(s) applied");
    }

    private static String require(String name) {
        String value = System.getenv(name);
        if (value == null || value.isBlank()) {
            throw new IllegalStateException(name + " is required");
        }
        return value;
    }
}
