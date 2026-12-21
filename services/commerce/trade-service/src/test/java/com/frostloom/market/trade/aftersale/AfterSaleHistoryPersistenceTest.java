package com.frostloom.market.trade.aftersale;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.catalog.JdbcProductNameReader;
import com.frostloom.market.trade.MigrationSql;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.sql.Timestamp;
import java.time.LocalDateTime;
import java.util.List;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Buyer and shop after-sale history against a real MySQL.
 *
 * <p>What is pinned: each read filters by the row's own subject or shop,
 * includes finished statuses alongside open ones, returns newest first, and
 * joins the product label through the order line while keeping the request's
 * own reason and refund snapshot.
 */
@Testcontainers
class AfterSaleHistoryPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcAfterSaleHistory history;

    @BeforeAll
    static void setUp() throws Exception {
        for (String migration : new String[] {
                "db/migration/V1__inventory.sql",
                "db/migration/V2__checkout_orders.sql",
                "db/migration/V3__payment_tasks.sql",
                "db/migration/V4__fulfillment.sql",
                "db/migration/V5__aftersale_refund.sql",
                "db/migration/V7__aftersale_command_key.sql",
                "db/migration/V22__after_sale_evidence.sql"}) {
            apply("trade", migration, false);
        }
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("CREATE DATABASE commerce");
        }
        for (String migration : new String[] {
                "db/migration/V2__catalog_pricing.sql",
                "db/migration/V5__catalog_entitlement_kind.sql"}) {
            apply("commerce", migration, true);
        }
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("GRANT SELECT ON commerce.product TO 'trade'@'%'");
        }
        org.springframework.jdbc.datasource.DriverManagerDataSource source =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        history = new JdbcAfterSaleHistory(source, new JdbcProductNameReader(source));
    }

    /**
     * Fails if the buyer list drops finished requests, sorts oldest first, or
     * includes another buyer's request.
     */
    @Test
    void aBuyerReadsOnlyTheirRequestsNewestFirstIncludingFinishedStates() throws Exception {
        long shop = SHOPS.incrementAndGet();
        long productId = seedProduct("手冲滤杯", shop);
        long lineId = seedLine(productId, shop);
        long rejected = seedRequest(lineId, "buyer-1", shop, 1, 12900L, "不想要了",
                "REJECTED", "2026-12-08T10:00:00");
        long succeeded = seedRequest(lineId, "buyer-1", shop, 2, 25800L, "漏发了",
                "SUCCEEDED", "2026-12-08T11:00:00");
        seedRequest(lineId, "buyer-2", shop, 1, 12900L, "破损", "REQUESTED",
                "2026-12-08T12:00:00");

        List<AfterSaleHistory.Entry> mine = history.forSubject("buyer-1", 100);

        assertEquals(List.of(succeeded, rejected), mine.stream().map(AfterSaleHistory.Entry::requestId).toList());
        assertEquals(List.of("SUCCEEDED", "REJECTED"),
                mine.stream().map(AfterSaleHistory.Entry::status).toList());
        assertEquals("手冲滤杯", mine.get(0).productName());
        assertEquals(2, mine.get(0).quantity());
        assertEquals(25800L, mine.get(0).refundCents());
        assertEquals("漏发了", mine.get(0).reason());
        assertEquals("buyer-1", mine.get(0).subjectId());
        assertEquals(shop, mine.get(0).shopId());
        assertNotNull(mine.get(0).createdAt());

        assertEquals(List.of(succeeded), history.forSubject("buyer-1", 1).stream()
                .map(AfterSaleHistory.Entry::requestId).toList());
    }

    /**
     * Fails if the buyer detail lookup is not scoped by subject. Another
     * buyer's request reads as absent rather than returned.
     */
    @Test
    void aBuyerDetailIsScopedToTheSubject() throws Exception {
        long shop = SHOPS.incrementAndGet();
        long productId = seedProduct("保温杯", shop);
        long lineId = seedLine(productId, shop);
        long own = seedRequest(lineId, "buyer-a", shop, 1, 9900L, "质量",
                "REQUESTED", "2026-12-08T10:00:00");
        long foreign = seedRequest(lineId, "buyer-b", shop, 1, 9900L, "质量",
                "REQUESTED", "2026-12-08T11:00:00");

        AfterSaleHistory.Entry entry = history.findForSubject(own, "buyer-a").orElseThrow();
        assertEquals(own, entry.requestId());
        assertEquals("保温杯", entry.productName());
        assertTrue(history.findForSubject(foreign, "buyer-a").isEmpty());
        assertTrue(history.findForSubject(99_999_999L, "buyer-a").isEmpty());
    }

    /**
     * Fails if a shop's history leaks another shop's request or hides finished
     * requests. Detail lookup is scoped by the same shop id.
     */
    @Test
    void aShopReadsOnlyItsRequestsNewestFirstAcrossStatuses() throws Exception {
        long shop = SHOPS.incrementAndGet();
        long otherShopId = SHOPS.incrementAndGet();
        long productSeven = seedProduct("手冲滤杯", shop);
        long productNine = seedProduct("磨豆机", otherShopId);
        long lineSeven = seedLine(productSeven, shop);
        long lineNine = seedLine(productNine, otherShopId);
        long requested = seedRequest(lineSeven, "buyer-s", shop, 1, 12900L, "漏发",
                "REQUESTED", "2026-12-08T10:00:00");
        long succeeded = seedRequest(lineSeven, "buyer-s", shop, 2, 25800L, "破损",
                "SUCCEEDED", "2026-12-08T11:00:00");
        long otherShop = seedRequest(lineNine, "buyer-s", otherShopId, 1, 19900L, "破损",
                "REQUESTED", "2026-12-08T12:00:00");

        List<AfterSaleHistory.Entry> shopHistory = history.forShop(shop, 100);

        assertEquals(List.of(succeeded, requested),
                shopHistory.stream().map(AfterSaleHistory.Entry::requestId).toList());
        assertTrue(shopHistory.stream().allMatch(e -> e.shopId() == shop));
        assertEquals("手冲滤杯", shopHistory.get(0).productName());
        assertEquals("SUCCEEDED", shopHistory.get(0).status());

        assertEquals(succeeded, history.findForShop(succeeded, shop).orElseThrow().requestId());
        assertTrue(history.findForShop(otherShop, shop).isEmpty());
        assertTrue(history.findForShop(99_999_999L, shop).isEmpty());
    }

    // ---- helpers ----

    private static final java.util.concurrent.atomic.AtomicLong SHOPS =
            new java.util.concurrent.atomic.AtomicLong(700_000);

    private static long seedProduct(String name, long shopId) throws Exception {
        try (Connection connection = openAsRoot();
                PreparedStatement statement = connection.prepareStatement(
                        "INSERT INTO commerce.product (shop_id, name, spec, status, version)"
                                + " VALUES (?, ?, '', 'PUBLISHED', 1)",
                        Statement.RETURN_GENERATED_KEYS)) {
            statement.setLong(1, shopId);
            statement.setString(2, name);
            statement.executeUpdate();
            try (ResultSet keys = statement.getGeneratedKeys()) {
                keys.next();
                return keys.getLong(1);
            }
        }
    }

    private static long seedLine(long productId, long shopId) throws Exception {
        try (Connection connection = open();
                PreparedStatement statement = connection.prepareStatement(
                        "INSERT INTO order_line (checkout_id, merchant_order_id, sku_id, product_id,"
                                + " shop_id, quantity, unit_price_cents, allocated_cents)"
                                + " VALUES (1, 1, ?, ?, ?, 3, 12900, 38700)",
                        Statement.RETURN_GENERATED_KEYS)) {
            statement.setLong(1, productId);
            statement.setLong(2, productId);
            statement.setLong(3, shopId);
            statement.executeUpdate();
            try (ResultSet keys = statement.getGeneratedKeys()) {
                keys.next();
                return keys.getLong(1);
            }
        }
    }

    private static long seedRequest(long lineId, String subjectId, long shopId, int quantity,
            long refundCents, String reason, String status, String createdAt) throws Exception {
        try (Connection connection = open();
                PreparedStatement statement = connection.prepareStatement(
                        "INSERT INTO after_sale_request (line_id, subject_id, shop_id, quantity,"
                                + " reason, command_key, refund_cents, status, version, generation,"
                                + " reversed_cents, created_at)"
                                + " VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 1, 0, ?)",
                        Statement.RETURN_GENERATED_KEYS)) {
            statement.setLong(1, lineId);
            statement.setString(2, subjectId);
            statement.setLong(3, shopId);
            statement.setInt(4, quantity);
            statement.setString(5, reason);
            statement.setString(6, "cmd-" + System.nanoTime());
            statement.setLong(7, refundCents);
            statement.setString(8, status);
            statement.setTimestamp(9, Timestamp.valueOf(LocalDateTime.parse(createdAt)));
            statement.executeUpdate();
            try (ResultSet keys = statement.getGeneratedKeys()) {
                keys.next();
                return keys.getLong(1);
            }
        }
    }

    private static void apply(String schema, String resource, boolean root) throws Exception {
        for (String sql : MigrationSql.statements(resource)) {
            try (Connection connection = root ? openAsRoot() : open();
                    Statement statement = connection.createStatement()) {
                statement.execute("USE " + schema);
                statement.execute(sql);
            }
        }
    }

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    private static Connection openAsRoot() throws SQLException {
        String url = "jdbc:mysql://" + MYSQL.getHost() + ":" + MYSQL.getMappedPort(3306) + "/";
        return DriverManager.getConnection(url, "root", MYSQL.getPassword());
    }
}
