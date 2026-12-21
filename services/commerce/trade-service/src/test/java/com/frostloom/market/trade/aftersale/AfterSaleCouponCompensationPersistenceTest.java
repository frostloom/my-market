package com.frostloom.market.trade.aftersale;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.MigrationSql;
import java.io.IOException;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.List;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Coupon compensation snapshots against real MySQL.
 *
 * <p>The checkout freezes each coupon's rule at confirm; a successful refund
 * writes a full-refund snapshot and one pending intent per coupon; the sweep
 * reads pending rows and the update records the ledger's confirmed outcome.
 */
@Testcontainers
class AfterSaleCouponCompensationPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcAfterSaleStore store;

    @BeforeAll
    static void setUp() throws Exception {
        for (String migration : new String[] {
                "db/migration/V2__checkout_orders.sql",
                "db/migration/V3__payment_tasks.sql",
                "db/migration/V4__fulfillment.sql",
                "db/migration/V5__aftersale_refund.sql",
                "db/migration/V7__aftersale_command_key.sql",
                "db/migration/V12__checkout_coupon.sql",
                "db/migration/V21__after_sale_coupon_compensation.sql",
                "db/migration/V22__after_sale_evidence.sql"}) {
            apply(migration);
        }
        store = new JdbcAfterSaleStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    @Test
    void checkoutSnapshotAndPendingIntentRoundTrip() throws Exception {
        execute("INSERT INTO checkout (id, subject_id, idem_key, payable_cents, shipping_method,"
                + " shipping_fee_cents, status) VALUES (10, 'buyer-1', 'k', 1000, 'flat', 0, 'PAID')");
        execute("INSERT INTO order_line (id, checkout_id, merchant_order_id, sku_id, product_id,"
                + " shop_id, quantity, unit_price_cents, allocated_cents)"
                + " VALUES (1, 10, 7, 1, 1, 1, 2, 500, 1000)");
        execute("INSERT INTO after_sale_budget (line_id, line_quantity, line_paid_cents,"
                + " reserved_units, refunded_units) VALUES (1, 2, 1000, 2, 0)");
        execute("INSERT INTO checkout_coupon (checkout_id, coupon_id, compensable)"
                + " VALUES (10, 55, TRUE), (10, 56, FALSE)");

        assertEquals(List.of(new AfterSaleRepository.CheckoutCoupon(55L, true),
                new AfterSaleRepository.CheckoutCoupon(56L, false)),
                store.checkoutCoupons(10L));
        assertFalse(store.checkoutFullyRefunded(10L));

        store.recordRefunded(1L, 1);
        assertFalse(store.checkoutFullyRefunded(10L),
                "one of two units still unrefunded is a partial refund");
        store.recordRefunded(1L, 1);
        assertTrue(store.checkoutFullyRefunded(10L),
                "every unit refunded is a full refund");

        store.recordCouponCompensation(9001L, 10L, 55L, true, true, "PENDING", null, null);
        store.recordCouponCompensation(9001L, 10L, 56L, false, true, "PENDING", null, null);
        // A replay keeps the original snapshot.
        store.recordCouponCompensation(9001L, 10L, 55L, false, false, "NOT_ALLOWED", null, null);

        List<AfterSaleRepository.CouponCompensationIntent> pending =
                store.pendingCouponCompensationsFor(9001L);
        assertEquals(2, pending.size());
        assertEquals(new AfterSaleRepository.CouponCompensationIntent(9001L, 10L, 55L, true, true),
                pending.get(0));

        store.updateCouponCompensation(9001L, 55L, "ISSUED", 777L, null);
        store.updateCouponCompensation(9001L, 56L, "NOT_ALLOWED", null, null);

        assertTrue(store.pendingCouponCompensations(100).isEmpty(),
                "confirmed outcomes leave the pending sweep");
    }

    private static void execute(String sql) throws SQLException {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            statement.execute(sql);
        }
    }

    private static void apply(String resource) throws IOException {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String sql : MigrationSql.statements(resource)) {
                statement.execute(sql);
            }
        } catch (SQLException e) {
            throw new IllegalStateException(e);
        }
    }
}
