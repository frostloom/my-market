package com.frostloom.market.edge;

import static org.junit.jupiter.api.Assertions.assertNotNull;

import java.io.File;
import java.util.zip.ZipFile;
import org.junit.jupiter.api.Test;

/**
 * Fails if the deployable artifact cannot migrate the schema it ships with.
 *
 * <p>The migration entry point lives in this module and runs from this module's
 * bootJar, so the jar is the deployment contract: the SQL must be inside it.
 * The copy tasks put each module's migrations into a separate source set, and a
 * source set that only the test runtime classpath sees is invisible to the jar.
 * The failure mode is silent — Flyway finds no migrations on disk, applies
 * zero, and the Job exits 0 against an empty schema.
 */
class PackagedMigrationsTest {

    /**
     * The bootJar path is supplied by the build (see build.gradle.kts). It is
     * required rather than optional: a test that skips itself when the wiring
     * is missing proves nothing about the artifact that actually ships.
     */
    @Test
    void theBootJarCarriesBothModulesMigrations() throws Exception {
        String path = System.getProperty("edge.bootJar");
        assertNotNull(path, "edge.bootJar is not set: the build must point this test at the jar");
        File jar = new File(path);
        assertNotNull(jar.exists() ? jar : null, "bootJar not found at " + path);

        try (ZipFile archive = new ZipFile(jar)) {
            assertNotNull(archive.getEntry("BOOT-INF/classes/db/migration/core/V1__account_merchant.sql"),
                    "core migrations are missing from the jar: Flyway would apply nothing");
            assertNotNull(archive.getEntry("BOOT-INF/classes/db/migration/trade/V12__checkout_coupon.sql"),
                    "trade migrations are missing from the jar: Flyway would apply nothing");
        }
    }
}
