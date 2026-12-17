package com.frostloom.market.trade.review;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.MigrationSql;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.List;
import java.util.Optional;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Delivery confirmation and the purchase fact it produces, against MySQL.
 *
 * <p>The review's entitlement is a fact about Trade's tables, and the two
 * adapters here are what produce it. The rules pinned: only a shipped parcel can
 * be confirmed, only its buyer may confirm it, a replay returns the original
 * delivery, and the fact a review reads says delivered only after the confirm —
 * not merely because the parcel left.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class DeliveryPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcDeliveryStore deliveries;
    private static JdbcPurchasedLinePort purchases;

    private static final String BUYER = "delivery-buyer-1";
    private static final String OTHER = "delivery-buyer-2";

    @BeforeAll
    static void migrate() throws Exception {
        for (String migration : new String[] {
            "db/migration/V1__inventory.sql",
            "db/migration/V2__checkout_orders.sql",
            "db/migration/V3__payment_tasks.sql",
            "db/migration/V4__fulfillment.sql",
            "db/migration/V5__aftersale_refund.sql",
            "db/migration/V13__delivery.sql"}) {
            for (String sql : MigrationSql.statements(migration)) {
                try (Connection connection = open(); Statement statement = connection.createStatement()) {
                    statement.execute(sql);
                }
            }
        }
        deliveries = new JdbcDeliveryStore(dataSource());
        purchases = new JdbcPurchasedLinePort(dataSource());
    }

    /**
     * Fails if confirming receipt does not change what a review sees. Before
     * the confirm the line is shipped, not delivered — and a review submitted
     * against it is refused.
     */
    @Test
    void aShippedParcelIsNotDeliveredUntilConfirmed() throws SQLException {
        long orderId = order("deliver-1", "SHIPPED");
        long lineId = line(orderId, 1);

        assertFalse(purchases.findLine(orderId, lineId).orElseThrow().delivered(),
                "a shipped parcel has not arrived");

        deliveries.confirm(BUYER, orderId, lineId, "confirm-1").orElseThrow();

        assertTrue(purchases.findLine(orderId, lineId).orElseThrow().delivered(),
                "the buyer confirmed receipt");
    }

    /**
     * Fails if a line that never shipped can be confirmed. Nothing is in
     * transit, so there is nothing to have received.
     */
    @Test
    void anUnshippedParcelCannotBeConfirmed() throws SQLException {
        long orderId = order("deliver-2", "READY");
        long lineId = line(orderId, 1);

        assertTrue(deliveries.confirm(BUYER, orderId, lineId, "confirm-1").isEmpty());
        assertEquals("READY", state(orderId, lineId));
    }

    /**
     * Fails if another buyer can confirm someone else's parcel. The checkout's
     * subject is the owner; the token must match it.
     */
    @Test
    void anotherBuyerCannotConfirm() throws SQLException {
        long orderId = order("deliver-3", "SHIPPED");
        long lineId = line(orderId, 1);

        assertThrows(com.frostloom.market.trade.checkout.ForbiddenException.class,
                () -> deliveries.confirm(OTHER, orderId, lineId, "confirm-1"));
        assertEquals("SHIPPED", state(orderId, lineId));
    }

    /**
     * Fails if a retried confirmation records a second delivery or moves the
     * task again. The command key is the deduplicator.
     */
    @Test
    void aReplayReturnsTheOriginalDelivery() throws SQLException {
        long orderId = order("deliver-4", "SHIPPED");
        long lineId = line(orderId, 1);

        JdbcDeliveryStore.Delivery first =
                deliveries.confirm(BUYER, orderId, lineId, "confirm-1").orElseThrow();
        JdbcDeliveryStore.Delivery replay =
                deliveries.confirm(BUYER, orderId, lineId, "confirm-1").orElseThrow();

        assertEquals(first.deliveryId(), replay.deliveryId());
        assertEquals(1, count("delivery", "order_id", orderId));
        assertEquals("DELIVERED", state(orderId, lineId));
    }

    /**
     * Fails if another buyer replaying the original command key reads the
     * delivery. Ownership is checked before the replay lookup.
     */
    @Test
    void anotherBuyerCannotReplayTheCommandKey() throws SQLException {
        long orderId = order("deliver-replay-other", "SHIPPED");
        long lineId = line(orderId, 1);
        deliveries.confirm(BUYER, orderId, lineId, "confirm-1").orElseThrow();

        assertThrows(com.frostloom.market.trade.checkout.ForbiddenException.class,
                () -> deliveries.confirm(OTHER, orderId, lineId, "confirm-1"));
    }

    /**
     * Fails if an already-delivered line answers with nothing on a new key. The
     * buyer may reload the page and confirm again; the fact is the same.
     */
    @Test
    void confirmingAnAlreadyDeliveredLineAnswersWithTheRecord() throws SQLException {
        long orderId = order("deliver-5", "SHIPPED");
        long lineId = line(orderId, 1);
        deliveries.confirm(BUYER, orderId, lineId, "confirm-1").orElseThrow();

        assertTrue(deliveries.confirm(BUYER, orderId, lineId, "confirm-2").isPresent(),
                "the delivery is a fact, not a one-shot command");
        assertEquals(1, count("delivery", "order_id", orderId),
                "a second command must not open a second delivery row");
    }

    /**
     * Fails if the refunded count is not carried into the purchase fact. The
     * badge is withdrawn by that count, and a fact that always said zero would
     * leave a fully refunded line looking bought.
     */
    @Test
    void theRefundedCountReachesTheFact() throws SQLException {
        long orderId = order("deliver-6", "DELIVERED");
        long lineId = line(orderId, 2);
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            statement.execute("INSERT INTO after_sale_budget"
                    + " (line_id, line_quantity, line_paid_cents, reserved_units, refunded_units)"
                    + " VALUES (" + lineId + ", 2, 5000, 0, 2)");
        }

        var fact = purchases.findLine(orderId, lineId).orElseThrow();

        assertEquals(2, fact.refundedUnits());
        assertTrue(fact.fullyRefunded());
    }

    /** Fails if the quantity and shop are lost: the badge's arithmetic needs both. */
    @Test
    void theFactCarriesQuantityShopAndBuyer() throws SQLException {
        long orderId = order("deliver-7", "DELIVERED");
        long lineId = line(orderId, 3);

        var fact = purchases.findLine(orderId, lineId).orElseThrow();

        assertEquals(BUYER, fact.buyerSubjectId());
        assertEquals(7L, fact.shopId());
        assertEquals(3, fact.quantity());
        assertEquals(0, fact.refundedUnits());
        assertFalse(fact.fullyRefunded());
    }

    /** Fails if an unknown line answers with a fabricated fact. */
    @Test
    void anUnknownLineHasNoFact() {
        assertEquals(Optional.empty(), purchases.findLine(999_999L, 999_998L));
    }

    // ---- fixtures ----

    private static long order(String tag, String taskState) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            statement.execute("INSERT INTO checkout (subject_id, idem_key, payable_cents,"
                    + " shipping_method, shipping_fee_cents, status, quote_version)"
                    + " VALUES ('" + BUYER + "', 'idem-" + tag + "', 5000, 'flat', 0,"
                    + " 'PAID', 1)", Statement.RETURN_GENERATED_KEYS);
            try (var keys = statement.getGeneratedKeys()) {
                keys.next();
                long orderId = keys.getLong(1);
                statement.execute("INSERT INTO fulfillment_group (checkout_id, kind)"
                        + " VALUES (" + orderId + ", 'PHYSICAL')");
                try (var groups = statement.executeQuery(
                        "SELECT MAX(id) FROM fulfillment_group WHERE checkout_id = " + orderId)) {
                    groups.next();
                    long groupId = groups.getLong(1);
                    statement.execute("INSERT INTO fulfillment_task"
                            + " (group_id, order_id, line_id, kind, quantity, amount_cents, plan_id,"
                            + " tenant_id, state, attempts, version)"
                            + " VALUES (" + groupId + ", " + orderId + ", 0, 'PHYSICAL', 1, 0, 0, 0,"
                            + " '" + taskState + "', 0, 0)");
                }
                return orderId;
            }
        }
    }

    /**
     * Adds a line and points its task at it.
     *
     * <p>The task is written before its line in {@link #order} because a task
     * names a line id that does not exist yet; the line is then given that id
     * by the database, so the task is updated to match.
     */
    private static long line(long orderId, int quantity) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            statement.execute("INSERT INTO order_line (checkout_id, merchant_order_id, sku_id,"
                    + " product_id, shop_id, quantity, unit_price_cents, allocated_cents)"
                    + " VALUES (" + orderId + ", 0, 1, 1, 7, " + quantity + ", 2500, 2500)",
                    Statement.RETURN_GENERATED_KEYS);
            try (var keys = statement.getGeneratedKeys()) {
                keys.next();
                long lineId = keys.getLong(1);
                statement.execute("UPDATE fulfillment_task SET line_id = " + lineId
                        + " WHERE order_id = " + orderId);
                return lineId;
            }
        }
    }

    private static String state(long orderId, long lineId) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery("SELECT state FROM fulfillment_task"
                        + " WHERE order_id = " + orderId + " AND line_id = " + lineId)) {
            rs.next();
            return rs.getString(1);
        }
    }

    private static int count(String table, String column, long value) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery(
                        "SELECT COUNT(*) FROM " + table + " WHERE " + column + " = " + value)) {
            rs.next();
            return rs.getInt(1);
        }
    }

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    private static javax.sql.DataSource dataSource() {
        org.springframework.jdbc.datasource.DriverManagerDataSource source =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }
}
