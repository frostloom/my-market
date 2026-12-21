package com.frostloom.market.trade.inventory;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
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
 * Catalog products become stockable before their first inventory ledger row exists.
 *
 * <p>The merchant inventory read joins products to the ledger; a product that
 * has never been stocked must still be visible with zero stock so the first
 * stock-in can create the ledger row. The test runs the real SQL against MySQL
 * so a return to the INNER JOIN or a ledger-column predicate fails the ordinary
 * build instead of only the live cluster suite.
 */
@Testcontainers
class JdbcShopInventoryReaderTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcShopInventoryReader reader;

    @BeforeAll
    static void setUp() throws Exception {
        applyMigration();
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            statement.execute("CREATE TABLE commerce.product ("
                    + " id BIGINT NOT NULL PRIMARY KEY,"
                    + " shop_id BIGINT NOT NULL,"
                    + " name VARCHAR(128) NOT NULL,"
                    + " status VARCHAR(20) NOT NULL)");
            statement.executeUpdate("INSERT INTO commerce.product (id, shop_id, name, status)"
                    + " VALUES (5001, 7, '未入库商品', 'PUBLISHED'),"
                    + " (5002, 8, '其他店铺商品', 'PUBLISHED')");
        }
        reader = new JdbcShopInventoryReader(new org.springframework.jdbc.datasource.DriverManagerDataSource(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword()));
    }

    @Test
    void productWithoutLedgerRowIsVisibleWithZeroStockAndAcceptsFirstStockIn() {
        List<ShopInventoryReader.StockRow> shopRows = reader.stockForShop(7L);
        assertEquals(1, shopRows.size(), "a product without a ledger row must still be listed");
        ShopInventoryReader.StockRow listed = shopRows.get(0);
        assertEquals(5001L, listed.skuId());
        assertEquals(5001L, listed.productId());
        assertEquals(7L, listed.shopId());
        assertEquals(0L, listed.ordinaryAvailable());
        assertEquals(0L, listed.version());

        ShopInventoryReader.StockRow zero = reader.stockForSku(7L, 5001L)
                .orElseThrow(() -> new AssertionError("first stock-in lookup must find the product"));
        assertEquals(5001L, zero.skuId());
        assertEquals(0L, zero.ordinaryAvailable());
        assertTrue(reader.stockForSku(8L, 5001L).isEmpty(),
                "another shop must not resolve a SKU it does not own");

        try (InventoryLedgerService ledger = new InventoryLedgerService(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword())) {
            ledger.stockIn(5001L, 5L, "首次入库", "first-stock-5001");
            ledger.stockIn(5001L, 5L, "首次入库", "first-stock-5001");
        }
        ShopInventoryReader.StockRow stocked = reader.stockForSku(7L, 5001L).orElseThrow();
        assertEquals(5L, stocked.ordinaryAvailable(), "one receipt must move stock once");
        assertEquals(5L, stocked.traceableTotal());
    }

    private static void applyMigration() throws IOException, SQLException {
        String sql = read("db/migration/V1__inventory.sql") + "\n"
                + read("db/migration/V8__inventory_movement.sql");
        StringBuilder withoutComments = new StringBuilder();
        for (String line : sql.split("\n")) {
            int marker = line.indexOf("--");
            withoutComments.append(marker >= 0 ? line.substring(0, marker) : line).append('\n');
        }
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            for (String part : withoutComments.toString().split(";")) {
                if (!part.isBlank()) {
                    statement.execute(part);
                }
            }
        }
    }

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    private static String read(String resource) throws IOException {
        try (InputStream in = JdbcShopInventoryReaderTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            if (in == null) {
                throw new IOException("missing resource " + resource);
            }
            return new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
    }
}
