package com.frostloom.market.health;

import java.lang.reflect.Proxy;
import java.sql.Connection;
import java.sql.SQLException;
import javax.sql.DataSource;

/**
 * Datasource doubles shared by the health tests.
 *
 * <p>Each one stands for a real failure mode rather than a mock of a call: a
 * refused port, a connection the pool hands back that no longer works, and a
 * healthy one. Test-only code, kept out of the production classes it exercises.
 */
final class TestDataSources {

    private TestDataSources() {
    }

    /** Like a stopped MySQL: every connect attempt is refused. */
    static DataSource unreachable() {
        return dataSource(() -> {
            throw new SQLException("Connection refused");
        });
    }

    /** Like a pool handing back a dead connection: it opens, then fails validation. */
    static DataSource invalid() {
        return dataSource(() -> connection(false));
    }

    /** Like a running MySQL: connects and validates. */
    static DataSource reachable() {
        return dataSource(() -> connection(true));
    }

    /** A healthy datasource that counts how many connections were opened. */
    static DataSource counting(java.util.concurrent.atomic.AtomicInteger opened) {
        return dataSource(() -> {
            opened.incrementAndGet();
            return connection(true);
        });
    }

    /**
     * A datasource whose connect attempt blocks until the returned latch is
     * released, standing in for a dropped route that never answers.
     */
    static DataSource hanging(java.util.concurrent.CountDownLatch release,
            java.util.concurrent.atomic.AtomicInteger opened) {
        return dataSource(() -> {
            opened.incrementAndGet();
            try {
                release.await();
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
                throw new SQLException("interrupted", e);
            }
            return connection(true);
        });
    }

    interface Connector {
        Connection open() throws Exception;
    }

    static DataSource dataSource(Connector connector) {
        return (DataSource) Proxy.newProxyInstance(
                DataSource.class.getClassLoader(), new Class<?>[] {DataSource.class},
                (proxy, method, args) -> {
                    if ("getConnection".equals(method.getName())) {
                        return connector.open();
                    }
                    return defaultValue(method.getReturnType());
                });
    }

    private static Connection connection(boolean valid) {
        return (Connection) Proxy.newProxyInstance(
                Connection.class.getClassLoader(), new Class<?>[] {Connection.class},
                (proxy, method, args) -> switch (method.getName()) {
                    case "isValid" -> valid;
                    case "close" -> null;
                    default -> defaultValue(method.getReturnType());
                });
    }

    private static Object defaultValue(Class<?> type) {
        if (!type.isPrimitive()) {
            return null;
        }
        if (type == boolean.class) {
            return false;
        }
        if (type == long.class) {
            return 0L;
        }
        if (type == double.class) {
            return 0d;
        }
        if (type == float.class) {
            return 0f;
        }
        return 0;
    }
}
