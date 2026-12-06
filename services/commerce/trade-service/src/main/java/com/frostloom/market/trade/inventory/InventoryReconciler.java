package com.frostloom.market.trade.inventory;

import java.util.ArrayList;
import java.util.List;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * Reads the ledger and reports differences; never writes.
 *
 * <p>The report has two independent witnesses for reservation state: the
 * ledger's {@code order_reserved} bucket and the sum of HELD reservation rows.
 * They should agree, and when they do not, that divergence is the finding —
 * not something to reconcile away automatically.
 */
public final class InventoryReconciler {

    private final JdbcTemplate jdbc;

    public InventoryReconciler(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        this.jdbc = new JdbcTemplate(source);
    }

    public InventoryReconciler(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    public InventoryReconciliationReport reconcile(long skuId) {
        LedgerRow row = jdbc.query(
                "SELECT ordinary_available, seckill_allocated, order_reserved, sold, traceable_total"
                        + " FROM inventory_ledger WHERE sku_id = ?",
                (rs, rowNum) -> new LedgerRow(
                        rs.getLong("ordinary_available"), rs.getLong("seckill_allocated"),
                        rs.getLong("order_reserved"), rs.getLong("sold"), rs.getLong("traceable_total")),
                skuId).stream().findFirst().orElse(new LedgerRow(0, 0, 0, 0, 0));

        Long heldReservations = jdbc.queryForObject(
                "SELECT COALESCE(SUM(quantity), 0) FROM inventory_reservation"
                        + " WHERE sku_id = ? AND status = 'HELD'", Long.class, skuId);
        long held = heldReservations == null ? 0 : heldReservations;

        List<String> differences = new ArrayList<>();
        long sum = row.available() + row.allocated() + row.reserved() + row.sold();
        if (sum != row.total()) {
            differences.add("conservation: buckets sum to " + sum + " but traceable total is " + row.total());
        }
        if (held != row.reserved()) {
            differences.add("reservation rows: ledger holds " + row.reserved()
                    + " but HELD reservations sum to " + held);
        }
        return new InventoryReconciliationReport(
                skuId, row.available(), row.allocated(), row.reserved(), row.sold(), row.total(), differences);
    }

    private record LedgerRow(long available, long allocated, long reserved, long sold, long total) {
    }
}
