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
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The reconciliation report, against a real MySQL.
 *
 * <p>The report is read-only by contract: it may describe a discrepancy but it
 * must never repair one. A reconciler that "fixes" the ledger turns a bug into
 * silent data loss, and the discrepancy is the evidence a human needs.
 */
@Testcontainers
class InventoryReconciliationTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static InventoryLedgerService ledger;
    private static InventoryReconciler reconciler;

    @BeforeAll
    static void setUp() throws Exception {
        applyMigration();
        ledger = new InventoryLedgerService(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        reconciler = new InventoryReconciler(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
    }

    private static void applyMigration() throws IOException, SQLException {
        String sql;
        try (InputStream in = InventoryReconciliationTest.class.getClassLoader()
                .getResourceAsStream("db/migration/V1__inventory.sql");
                InputStream movements = InventoryReconciliationTest.class.getClassLoader()
                        .getResourceAsStream("db/migration/V8__inventory_movement.sql")) {
            assertTrue(in != null, "V1__inventory.sql must be on the test classpath");
            assertTrue(movements != null, "V8__inventory_movement.sql must be on the test classpath");
            sql = new String(in.readAllBytes(), StandardCharsets.UTF_8) + "\n"
                    + new String(movements.readAllBytes(), StandardCharsets.UTF_8);
        }
        StringBuilder withoutComments = new StringBuilder();
        for (String line : sql.split("\n")) {
            int marker = line.indexOf("--");
            withoutComments.append(marker >= 0 ? line.substring(0, marker) : line).append('\n');
        }
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String part : withoutComments.toString().split(";")) {
                if (!part.isBlank()) {
                    statement.execute(part);
                }
            }
        }
    }

    /**
     * Fails if the report derives its numbers from anything but the ledger.
     *
     * <p>The reservation rows are the second witness: {@code order_reserved}
     * must equal the sum of HELD reservations for the SKU, and a divergence
     * between the two is exactly what reconciliation exists to surface.
     */
    @Test
    void reportShowsConservedStockForASkuWithAMatchingReservation() {
        long sku = 2001L;
        ledger.stockIn(sku, 5, "seed", "recon-seed");
        ledger.reserve(sku, 2, OwnerType.CUSTOMER, 1, "recon-reserve");

        InventoryReconciliationReport report = reconciler.reconcile(sku);

        assertEquals(3, report.available());
        assertEquals(2, report.reserved());
        assertEquals(0, report.allocated());
        assertEquals(0, report.sold());
        assertEquals(5, report.traceableTotal());
        assertTrue(report.conserved(), "available + allocated + reserved + sold must equal the total");
        assertTrue(report.reservationRowsMatch(),
                "order_reserved must equal the sum of HELD reservations");
        assertTrue(report.differences().isEmpty(), "a healthy SKU has no differences: " + report.differences());
    }

    /**
     * Fails if a diverging ledger is reported as healthy, or if the report
     * repairs it.
     *
     * <p>The divergence is a HELD reservation with no matching movement in the
     * ledger's {@code order_reserved} bucket — what a crashed process leaves
     * behind between the two writes. The report must name it and leave it in
     * place for a human to explain.
     */
    @Test
    void reportNamesADifferenceRatherThanRepairingIt() {
        long sku = 2002L;
        ledger.stockIn(sku, 4, "seed", "recon-seed-2");
        insertStrayHeldReservation(sku, 3);

        InventoryReconciliationReport report = reconciler.reconcile(sku);

        assertTrue(report.conserved(), "the buckets themselves are consistent");
        assertTrue(!report.reservationRowsMatch(),
                "the stray HELD reservation must make the rows disagree with the bucket");
        assertTrue(report.differences().stream().anyMatch(d -> d.startsWith("reservation rows")),
                "the difference must name the reservation rows, was: " + report.differences());
        assertEquals(3, heldReservationSum(sku), "the report must not have deleted the stray row");
    }

    private static void insertStrayHeldReservation(long sku, long quantity) {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            statement.execute("INSERT INTO inventory_reservation"
                    + " (sku_id, quantity, owner_type, owner_id, idem_key, status)"
                    + " VALUES (" + sku + ", " + quantity + ", 'CUSTOMER', 99, 'stray', 'HELD')");
        } catch (SQLException e) {
            throw new IllegalStateException("could not insert the stray reservation", e);
        }
    }

    private static long heldReservationSum(long sku) {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement();
                var rs = statement.executeQuery("SELECT COALESCE(SUM(quantity), 0)"
                        + " FROM inventory_reservation WHERE sku_id = " + sku + " AND status = 'HELD'")) {
            rs.next();
            return rs.getLong(1);
        } catch (SQLException e) {
            throw new IllegalStateException("could not read the held reservations", e);
        }
    }
}
