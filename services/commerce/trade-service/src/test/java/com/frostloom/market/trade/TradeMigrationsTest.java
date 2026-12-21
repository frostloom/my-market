package com.frostloom.market.trade;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.List;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The trade schema, applied in the order a deployment applies it.
 *
 * <p>Until these run as one sequence, each migration is only known to work
 * alone. V3 alters a table V2 creates, so the order is part of the schema's
 * contract; a migration that references a table the previous one has not
 * created fails here rather than in a cluster.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class TradeMigrationsTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static final String[] MIGRATIONS = {
        "db/migration/V1__inventory.sql",
        "db/migration/V2__checkout_orders.sql",
        "db/migration/V3__payment_tasks.sql",
        "db/migration/V4__fulfillment.sql",
        "db/migration/V5__aftersale_refund.sql",
        "db/migration/V6__seckill_reservation.sql",
        "db/migration/V7__aftersale_command_key.sql",
        "db/migration/V8__inventory_movement.sql",
        "db/migration/V9__cart.sql",
        "db/migration/V10__checkout_reservation.sql",
        "db/migration/V11__fulfillment_lease.sql",
        "db/migration/V12__checkout_coupon.sql",
        "db/migration/V13__delivery.sql",
        "db/migration/V14__seckill_item_snapshot.sql",
        "db/migration/V15__seckill_payment_lifecycle.sql",
        "db/migration/V16__seckill_release_resellable.sql",
        "db/migration/V17__seckill_refund.sql",
        "db/migration/V18__seckill_refund_execution.sql",
        "db/migration/V19__preview_consumption.sql",
        "db/migration/V20__checkout_shipping_address.sql",
        "db/migration/V21__after_sale_coupon_compensation.sql",
        "db/migration/V22__after_sale_evidence.sql",
    };

    @BeforeAll
    static void migrateOnce() throws Exception {
        // One sequence per container: the migrations are the fixture, and the
        // tests read the schema it produced.
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            applyAll(statement);
        }
    }

    /**
     * Fails if the migrations cannot be applied in order. Every table the three
     * files create must exist afterwards.
     */
    @Test
    void theMigrationsApplyInOrder() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            List<String> tables = tableNames(statement);
            assertTrue(tables.containsAll(List.of(
                            "inventory_ledger", "inventory_reservation", "inventory_allocation",
                            "checkout", "merchant_order", "order_line", "fulfillment_group",
                            "fulfillment_group_line", "checkout_preview",
                            "payment_attempt", "payment_deadline_task", "outbox_event", "inbox_event",
                            "fulfillment_task", "fulfillment_execution", "fulfillment_effect",
                            "after_sale_request", "after_sale_budget", "after_sale_refund",
                            "seckill_reservation", "seckill_payment_attempt", "seckill_refund",
                            "inventory_movement",
                            "cart", "cart_line", "cart_line_command", "checkout_id_seq",
                            "checkout_reservation", "checkout_coupon", "delivery",
                            "after_sale_coupon_compensation")),
                    "missing tables: " + tables);
        }
    }

    /**
     * Fails if V13's deduplicating keys are absent. The line key stops a second
     * delivery for one parcel; the command key makes a redelivered confirm a
     * replay rather than a second row. Without either, a retried confirmation
     * either fails on the wrong constraint or writes twice.
     */
    @Test
    void theDeliveryCarriesItsTwoUniqueKeys() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            assertEquals(1, countIndex(statement, "delivery", "uk_delivery_line"));
            assertEquals(1, countIndex(statement, "delivery", "uk_delivery_command"));
        }
    }

    /**
     * Fails if V6's allocation columns are absent. The seckill reserve is one
     * conditional update on {@code held}, and a campaign end reads
     * {@code returned}; without the columns neither is possible.
     */
    @Test
    void theAllocationCarriesTheSeckillCountersV6Adds() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            assertEquals(1, countColumns(statement, "inventory_allocation", "held"));
            assertEquals(1, countColumns(statement, "inventory_allocation", "activity_id"));
            assertEquals(1, countColumns(statement, "inventory_allocation", "returned"));
        }
    }

    /**
     * Fails if V4's alteration of the fulfilment group is absent. A group
     * completes only when all its units do, and that needs a status column.
     */
    @Test
    void theFulfillmentGroupCarriesTheStatusV4Adds() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            assertEquals(1, countColumns(statement, "fulfillment_group", "status"),
                    "fulfillment_group.status must exist");
        }
    }

    /**
     * Fails if V3's alteration of the checkout is absent. The quote version is
     * what a payment binds to; without the column every payment is stale.
     */
    @Test
    void theCheckoutCarriesTheQuoteVersionV3Adds() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            assertEquals(1, countColumns(statement, "checkout", "quote_version"),
                    "checkout.quote_version must exist");
        }
    }

    /**
     * Fails if the reservation can become a paid order without the buyer,
     * state and stock columns the payment transaction writes.
     */
    @Test
    void theSeckillOrderCarriesItsPaymentLifecycle() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            for (String column : List.of("tenant_id", "status", "paid_at", "closed_at",
                    "closed_reason")) {
                assertEquals(1, countColumns(statement, "seckill_reservation", column),
                        "seckill_reservation." + column + " must exist");
            }
            assertEquals(1, countColumns(statement, "inventory_allocation", "sold"),
                    "inventory_allocation.sold must exist");
            assertEquals(1, countColumns(statement, "inventory_allocation", "closed"),
                    "inventory_allocation.closed must exist");
            assertEquals(1, countColumns(statement, "seckill_reservation", "refunded_at"),
                    "seckill_reservation.refunded_at must exist");
            for (String column : List.of("attempts", "next_run_at", "lease_owner", "lease_until",
                    "last_error")) {
                assertEquals(1, countColumns(statement, "seckill_refund", column),
                        "seckill_refund." + column + " must exist");
            }
            assertEquals(1, countColumns(statement, "inventory_allocation", "refunded"),
                    "inventory_allocation.refunded must exist");
            assertEquals(1, countIndex(statement, "seckill_payment_attempt",
                    "uk_seckill_payment_order"));
            assertEquals(1, countIndex(statement, "seckill_payment_attempt",
                    "uk_seckill_payment_trade"));
            assertEquals(1, countIndex(statement, "seckill_refund", "uk_seckill_refund_order"));
            assertEquals(1, countIndex(statement, "seckill_refund", "uk_seckill_refund_ref"));
            assertEquals(1, countIndex(statement, "seckill_refund", "idx_seckill_refund_due"));
        }
    }

    /**
     * Fails if a comment containing a semicolon is split in half. The splitter
     * is part of the test harness, but a migration that the harness cannot read
     * is a migration Flyway would have to be trusted with unverified.
     */
    @Test
    void aSemicolonInsideACommentDoesNotSplitAStatement() {
        List<String> statements = MigrationSql.split(
                "CREATE TABLE t (a INT COMMENT 'one; two');\nSELECT 1;");

        assertEquals(2, statements.size(), statements.toString());
        assertTrue(statements.get(0).contains("'one; two'"), statements.get(0));
    }

    // ---- helpers ----

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    private static void applyAll(Statement statement) throws Exception {
        for (String migration : MIGRATIONS) {
            for (String sql : MigrationSql.statements(migration)) {
                statement.execute(sql);
            }
        }
    }

    private static List<String> tableNames(Statement statement) throws SQLException {
        List<String> names = new ArrayList<>();
        try (ResultSet rows = statement.executeQuery(
                "SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")) {
            while (rows.next()) {
                names.add(rows.getString(1));
            }
        }
        return names;
    }

    private static int countColumns(Statement statement, String table, String column) throws SQLException {
        try (ResultSet rows = statement.executeQuery(
                "SELECT COUNT(*) FROM information_schema.columns"
                        + " WHERE table_schema = DATABASE() AND table_name = '" + table + "'"
                        + " AND column_name = '" + column + "'")) {
            rows.next();
            return rows.getInt(1);
        }
    }

    private static int countIndex(Statement statement, String table, String index) throws SQLException {
        try (ResultSet rows = statement.executeQuery(
                "SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics"
                        + " WHERE table_schema = DATABASE() AND table_name = '" + table + "'"
                        + " AND index_name = '" + index + "'")) {
            rows.next();
            return rows.getInt(1);
        }
    }

    /** Fails if the checkout cannot persist the frozen shipping address snapshot. */
    @Test
    void theCheckoutCarriesShippingAddressSnapshotColumns() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            assertEquals(1, countColumns(statement, "checkout", "shipping_address_id"));
            assertEquals(1, countColumns(statement, "checkout", "shipping_recipient"));
            assertEquals(1, countColumns(statement, "checkout", "shipping_detail"));
        }
    }
}
