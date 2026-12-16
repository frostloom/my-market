package com.frostloom.market.account;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.Optional;
import java.util.concurrent.atomic.AtomicReference;
import org.junit.jupiter.api.Test;

/**
 * The Billing workspace access client.
 *
 * <p>Each test names the production change that would make it fail: dropping
 * the verified-subject header, accepting a role without checking the record,
 * or translating an outage into an authorization answer.
 */
class BillingWorkspaceClientTest {

    private static final String SUBJECT = "9f2c1e40-6a3b-4d55-9d8e-0b7f1c2a4e11";
    private static final String TOKEN = "control-token";

    @Test
    void anActiveOwnerGrantCarriesBillingRoleAndKind() throws Exception {
        AtomicReference<String> path = new AtomicReference<>();
        AtomicReference<String> token = new AtomicReference<>();
        AtomicReference<String> subject = new AtomicReference<>();
        try (Authority authority = Authority.reply(200,
                "{\"workspace_id\":42,\"kind\":\"ORGANIZATION\",\"role\":\"OWNER\"}",
                path, token, subject)) {
            BillingWorkspaceClient client = client(authority);

            Optional<BillingWorkspaceClient.WorkspaceGrant> grant =
                    client.findAccess(SUBJECT, 42L);

            assertTrue(grant.isPresent());
            assertEquals("OWNER", grant.get().role());
            assertEquals("ORGANIZATION", grant.get().kind());
            assertTrue(grant.get().isOwner());
            assertEquals("/ai/workspaces/42/access", path.get());
            assertEquals(TOKEN, token.get());
            assertEquals(SUBJECT, subject.get());
        }
    }

    @Test
    void aNonOwnerGrantIsNotAnOwner() throws Exception {
        try (Authority authority = Authority.reply(200,
                "{\"workspace_id\":42,\"kind\":\"ORGANIZATION\",\"role\":\"DEVELOPER\"}",
                new AtomicReference<>(), new AtomicReference<>(), new AtomicReference<>())) {
            Optional<BillingWorkspaceClient.WorkspaceGrant> grant =
                    client(authority).findAccess(SUBJECT, 42L);

            assertTrue(grant.isPresent());
            assertFalse(grant.get().isOwner());
        }
    }

    @Test
    void forbiddenOrMissingWorkspaceAnswersEmpty() throws Exception {
        for (int status : new int[] {403, 404}) {
            try (Authority authority = Authority.reply(status, "{}", new AtomicReference<>(),
                    new AtomicReference<>(), new AtomicReference<>())) {
                assertEquals(Optional.empty(), client(authority).findAccess(SUBJECT, 42L));
            }
        }
    }

    @Test
    void anInvalidOrUnownedWorkspaceIdIsAnsweredWithoutCallingBilling() {
        BillingWorkspaceClient unconfigured = new BillingWorkspaceClient("", "");
        assertEquals(Optional.empty(), unconfigured.findAccess(SUBJECT, 0L));
        assertEquals(Optional.empty(), unconfigured.findAccess(" ", 42L));
    }

    @Test
    void aMissingConfigurationFailsClosed() {
        BillingWorkspaceClient unconfigured = new BillingWorkspaceClient("", "");
        assertThrows(WorkspaceAuthorityUnavailableException.class,
                () -> unconfigured.findAccess(SUBJECT, 42L));
    }

    @Test
    void authorityErrorsFailClosed() throws Exception {
        for (int status : new int[] {401, 500, 503}) {
            try (Authority authority = Authority.reply(status, "{}", new AtomicReference<>(),
                    new AtomicReference<>(), new AtomicReference<>())) {
                assertThrows(WorkspaceAuthorityUnavailableException.class,
                        () -> client(authority).findAccess(SUBJECT, 42L));
            }
        }
    }

    @Test
    void aMalformedAccessRecordFailsClosed() throws Exception {
        for (String body : new String[] {
                "{\"workspace_id\":99,\"kind\":\"ORGANIZATION\",\"role\":\"OWNER\"}",
                "{\"workspace_id\":42,\"kind\":\"TEAM\",\"role\":\"OWNER\"}",
                "{\"workspace_id\":42,\"kind\":\"ORGANIZATION\",\"role\":\"\"}",
                "not-json", ""}) {
            try (Authority authority = Authority.reply(200, body, new AtomicReference<>(),
                    new AtomicReference<>(), new AtomicReference<>())) {
                assertThrows(WorkspaceAuthorityUnavailableException.class,
                        () -> client(authority).findAccess(SUBJECT, 42L));
            }
        }
    }

    @Test
    void anUnreachableAuthorityFailsClosed() throws Exception {
        Authority authority = Authority.reply(200,
                "{\"workspace_id\":42,\"kind\":\"PERSONAL\",\"role\":\"OWNER\"}",
                new AtomicReference<>(), new AtomicReference<>(), new AtomicReference<>());
        BillingWorkspaceClient client = client(authority);
        authority.close();

        assertThrows(WorkspaceAuthorityUnavailableException.class,
                () -> client.findAccess(SUBJECT, 42L));
    }

    private static BillingWorkspaceClient client(Authority authority) {
        return new BillingWorkspaceClient("http://127.0.0.1:" + authority.port() + "/", TOKEN,
                java.net.http.HttpClient.newHttpClient(), Duration.ofSeconds(2));
    }

    private static final class Authority implements AutoCloseable {
        private final HttpServer server;

        private Authority(HttpServer server) {
            this.server = server;
        }

        static Authority reply(int status, String body, AtomicReference<String> path,
                AtomicReference<String> token, AtomicReference<String> subject) throws IOException {
            HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
            server.createContext("/ai/workspaces/", exchange -> {
                path.set(exchange.getRequestURI().getPath());
                token.set(exchange.getRequestHeaders().getFirst("X-Control-Token"));
                subject.set(exchange.getRequestHeaders().getFirst("X-Market-Subject"));
                byte[] bytes = body.getBytes(StandardCharsets.UTF_8);
                exchange.getResponseHeaders().set("Content-Type", "application/json");
                exchange.sendResponseHeaders(status, bytes.length);
                exchange.getResponseBody().write(bytes);
                exchange.close();
            });
            server.start();
            return new Authority(server);
        }

        int port() {
            return server.getAddress().getPort();
        }

        @Override
        public void close() {
            server.stop(0);
        }
    }
}
