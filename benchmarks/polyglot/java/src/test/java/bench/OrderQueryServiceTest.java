package bench;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import bench.v1.GetOrderRequest;
import bench.v1.OrderReply;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.PreparedStatement;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.concurrent.Callable;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.Assumptions;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.ValueSource;

/**
 * The order query must return the seeded row exactly, be tenant-scoped, and
 * never mutate on read. It needs a real MySQL because the query is the thing
 * under test; the test skips when BENCH_MYSQL_JDBC_URL is unset — no silent
 * default endpoint.
 *
 * <p>The Go test reads BENCH_MYSQL_DSN in go-sql-driver syntax. A JDBC URL is a
 * different grammar, so this side takes its own variable rather than pretending
 * the two can share one string.
 */
class OrderQueryServiceTest {

    private static final String SCHEMA = "bench_test";

    private Connection conn;
    private OrderQueryService service;

    @BeforeEach
    void setUp() throws Exception {
        String url = System.getenv("BENCH_MYSQL_JDBC_URL");
        Assumptions.assumeTrue(url != null && !url.isBlank(),
                "BENCH_MYSQL_JDBC_URL not set: order query integration test disabled");
        conn = DriverManager.getConnection(url);
        try (Statement st = conn.createStatement()) {
            st.execute("CREATE SCHEMA IF NOT EXISTS `" + SCHEMA + "`");
            st.execute("CREATE TABLE IF NOT EXISTS `" + SCHEMA + "`.bench_orders ("
                    + "order_no VARCHAR(32) PRIMARY KEY, tenant_id BIGINT UNSIGNED NOT NULL, "
                    + "status VARCHAR(16) NOT NULL, amount_cent BIGINT NOT NULL, created_at_ms BIGINT NOT NULL)");
            st.execute("DELETE FROM `" + SCHEMA + "`.bench_orders");
        }
        // The production path borrows from a pool, where close() returns the
        // connection. The service uses try-with-resources, so this wrapper must
        // hand back a connection whose close() is a no-op — otherwise the first
        // query closes the only connection and every later one fails.
        java.sql.Connection held = conn;
        service = new OrderQueryService(new javax.sql.DataSource() {
            @Override
            public java.sql.Connection getConnection() {
                return (java.sql.Connection) java.lang.reflect.Proxy.newProxyInstance(
                        java.sql.Connection.class.getClassLoader(),
                        new Class<?>[]{java.sql.Connection.class},
                        (proxy, method, args) -> {
                            if (method.getName().equals("close")) {
                                return null;  // a pool would return it, not close it
                            }
                            try {
                                return method.invoke(held, args);
                            } catch (java.lang.reflect.InvocationTargetException e) {
                                throw e.getCause();
                            }
                        });
            }

            @Override
            public java.sql.Connection getConnection(String u, String p) {
                return held;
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
            public <T> T unwrap(Class<T> iface) {
                return null;
            }

            @Override
            public boolean isWrapperFor(Class<?> iface) {
                return false;
            }
        }, SCHEMA);
    }

    @AfterEach
    void tearDown() throws SQLException {
        if (conn != null) {
            conn.close();
        }
    }

    private void seed(String orderNo, long tenant, long amount) throws SQLException {
        try (PreparedStatement ps = conn.prepareStatement(
                "REPLACE INTO `" + SCHEMA + "`.bench_orders VALUES (?,?,?,?,?)")) {
            ps.setString(1, orderNo);
            ps.setLong(2, tenant);
            ps.setString(3, "created");
            ps.setLong(4, amount);
            ps.setLong(5, System.currentTimeMillis());
            ps.executeUpdate();
        }
    }

    @ParameterizedTest
    @ValueSource(strings = {"platform", "virtual"})
    void returnsExactFields(String threadModel) throws Exception {
        seed("B0001", 7001, 1234);
        OrderReply reply = on(threadModel, () -> service.getOrder(GetOrderRequest.newBuilder()
                .setOrderNo("B0001").setTenantId(7001).build()));
        assertEquals("B0001", reply.getOrderNo());
        assertEquals(7001, reply.getTenantId());
        assertEquals("created", reply.getStatus());
        assertEquals(1234, reply.getAmountCent());
        assertNotEquals(0, reply.getCreatedAtMs());
    }

    /** Another tenant cannot read this order. */
    @Test
    void isTenantScoped() throws Exception {
        seed("B0002", 7002, 500);
        Exception e = assertThrows(Exception.class, () -> service.getOrder(GetOrderRequest.newBuilder()
                .setOrderNo("B0002").setTenantId(9999).build()));
        assertEquals("orderquery: order not found", e.getMessage());
    }

    /** Repeated reads leave the row unchanged. */
    @Test
    void doesNotMutate() throws Exception {
        seed("B0003", 7003, 777);
        for (int i = 0; i < 3; i++) {
            OrderReply reply = service.getOrder(GetOrderRequest.newBuilder()
                    .setOrderNo("B0003").setTenantId(7003).build());
            assertEquals(777, reply.getAmountCent());
            assertEquals("created", reply.getStatus());
        }
    }

    private <T> T on(String threadModel, Callable<T> task) throws Exception {
        if (threadModel.equals("virtual")) {
            try (ExecutorService pool = Executors.newVirtualThreadPerTaskExecutor()) {
                return pool.submit(task).get();
            }
        }
        return task.call();
    }
}
