package com.frostloom.market.edge.account;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.BillingWorkspaceClient;
import com.frostloom.market.account.WorkspaceAuthorityUnavailableException;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.security.PrincipalContext;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.io.InputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import java.util.OptionalLong;
import java.util.concurrent.atomic.AtomicReference;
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
    private static final String CONTROL_TOKEN = "edge-workspace-token";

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

    /**
     * Fails if the controller persists a caller-named workspace without an
     * active ownership grant from Billing, or trusts the request's kind over
     * Billing's answer.
     */
    @Test
    void anActiveOwnerIsMappedUsingBillingsKind() throws Exception {
        String subject = "owner-" + SUBJECT;
        try (Authority authority = Authority.reply(200,
                "{\"workspace_id\":9105,\"kind\":\"ORGANIZATION\",\"role\":\"OWNER\"}")) {
            WorkspaceMembershipController controller = controller(authority);

            controller.add(principal(subject),
                    new WorkspaceMembershipController.AddWorkspaceRequest(9105L, "PERSONAL", true,
                            "forged-subject"));

            assertEquals(OptionalLong.of(9105L), store.defaultWorkspaceFor(subject));
            assertEquals("ORGANIZATION", persistedKind(subject, 9105L));
            assertEquals("/ai/workspaces/9105/access", authority.path.get());
            assertEquals(CONTROL_TOKEN, authority.token.get());
            assertEquals(subject, authority.subject.get());
            assertEquals(OptionalLong.empty(), store.defaultWorkspaceFor("forged-subject"));
        }
    }

    @Test
    void aNonOwnerCannotWriteMapping() throws Exception {
        String subject = "developer-" + SUBJECT;
        try (Authority authority = Authority.reply(200,
                "{\"workspace_id\":9106,\"kind\":\"ORGANIZATION\",\"role\":\"DEVELOPER\"}")) {
            assertThrows(ForbiddenException.class, () -> controller(authority).add(
                    principal(subject),
                    new WorkspaceMembershipController.AddWorkspaceRequest(9106L, "ORGANIZATION",
                            true, null)));

            assertEquals(OptionalLong.empty(), store.defaultWorkspaceFor(subject));
        }
    }

    @Test
    void aRemovedOrUnknownWorkspaceCannotWriteMapping() throws Exception {
        for (int status : new int[] {403, 404}) {
            String subject = "removed-" + status + "-" + SUBJECT;
            try (Authority authority = Authority.reply(status, "{}")) {
                assertThrows(ForbiddenException.class, () -> controller(authority).add(
                        principal(subject),
                        new WorkspaceMembershipController.AddWorkspaceRequest(9107L, "PERSONAL",
                                true, null)));
                assertEquals(OptionalLong.empty(), store.defaultWorkspaceFor(subject));
            }
        }
    }

    @Test
    void aBillingOutageFailsClosed() throws Exception {
        String subject = "outage-" + SUBJECT;
        try (Authority authority = Authority.reply(500, "{}")) {
            assertThrows(WorkspaceAuthorityUnavailableException.class, () -> controller(authority)
                    .add(principal(subject),
                            new WorkspaceMembershipController.AddWorkspaceRequest(9108L,
                                    "PERSONAL", true, null)));
            assertEquals(OptionalLong.empty(), store.defaultWorkspaceFor(subject));
        }
    }

    // ---- helpers ----

    private static PrincipalContext principal(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private static WorkspaceMembershipController controller(Authority authority) {
        return new WorkspaceMembershipController(store, new BillingWorkspaceClient(
                "http://127.0.0.1:" + authority.port(), CONTROL_TOKEN));
    }

    private static String persistedKind(String subject, long workspaceId) throws SQLException {
        try (Connection connection = open();
                PreparedStatement statement = connection.prepareStatement(
                        "SELECT workspace_kind FROM ai_workspace_membership"
                                + " WHERE subject_id = ? AND workspace_id = ?")) {
            statement.setString(1, subject);
            statement.setLong(2, workspaceId);
            try (ResultSet rows = statement.executeQuery()) {
                assertTrue(rows.next(), "membership row was not written");
                return rows.getString(1);
            }
        }
    }

    private static final class Authority implements AutoCloseable {
        private final HttpServer server;
        private final AtomicReference<String> path = new AtomicReference<>();
        private final AtomicReference<String> token = new AtomicReference<>();
        private final AtomicReference<String> subject = new AtomicReference<>();

        private Authority(HttpServer server) {
            this.server = server;
        }

        static Authority reply(int status, String body) throws IOException {
            HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
            Authority authority = new Authority(server);
            server.createContext("/ai/workspaces/", exchange -> {
                authority.path.set(exchange.getRequestURI().getPath());
                authority.token.set(exchange.getRequestHeaders().getFirst("X-Control-Token"));
                authority.subject.set(exchange.getRequestHeaders().getFirst("X-Market-Subject"));
                byte[] bytes = body.getBytes(StandardCharsets.UTF_8);
                exchange.getResponseHeaders().set("Content-Type", "application/json");
                exchange.sendResponseHeaders(status, bytes.length);
                exchange.getResponseBody().write(bytes);
                exchange.close();
            });
            server.start();
            return authority;
        }

        int port() {
            return server.getAddress().getPort();
        }

        @Override
        public void close() {
            server.stop(0);
        }
    }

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
