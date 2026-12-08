package com.frostloom.market.trade;

import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.File;
import java.util.zip.ZipEntry;
import java.util.zip.ZipFile;
import org.junit.jupiter.api.Test;

/**
 * Fails if the deployable jar cannot open a gRPC channel.
 *
 * <p>The Billing client is built with {@code Grpc.newChannelBuilder}, which
 * resolves a channel provider at runtime. {@code grpc-netty-shaded} was a
 * {@code testImplementation} dependency: every in-process test passed because
 * the test classpath had it, while the bootJar did not. A deployment with
 * Billing wired then failed to start with "No functional channel service
 * provider found" — the same configuration that works in tests.
 *
 * <p>The jar is the contract, so the assertion is on the jar.
 */
class PackagedGrpcTransportTest {

    @Test
    void theBootJarCarriesAGrpcChannelProvider() throws Exception {
        String path = System.getProperty("trade.bootJar");
        assertNotNull(path, "trade.bootJar is not set: the build must point this test at the jar");
        File jar = new File(path);
        assertTrue(jar.isFile(), "bootJar not found at " + path);

        boolean provider = false;
        try (ZipFile archive = new ZipFile(jar)) {
            var entries = archive.entries();
            while (entries.hasMoreElements()) {
                ZipEntry entry = entries.nextElement();
                String name = entry.getName();
                // grpc-netty-shaded ships the provider under this path; a jar
                // without it cannot construct a channel in any environment.
                if (name.startsWith("BOOT-INF/lib/grpc-netty-shaded-")
                        && name.endsWith(".jar")) {
                    provider = true;
                    break;
                }
            }
        }
        assertTrue(provider,
                "grpc-netty-shaded is missing from the jar: a Billing-wired deployment cannot open a channel");
    }
}
