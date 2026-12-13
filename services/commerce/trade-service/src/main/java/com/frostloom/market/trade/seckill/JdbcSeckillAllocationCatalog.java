package com.frostloom.market.trade.seckill;

import com.frostloom.market.trade.inventory.InventoryLedgerService;
import java.util.List;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/** JDBC-backed allocation provisioning using the existing unique idem_key. */
public final class JdbcSeckillAllocationCatalog implements SeckillAllocationCatalog {

    private final InventoryLedgerService ledger;
    private final JdbcTemplate jdbc;

    public JdbcSeckillAllocationCatalog(DataSource dataSource) {
        this(new InventoryLedgerService(dataSource), dataSource);
    }

    public JdbcSeckillAllocationCatalog(InventoryLedgerService ledger, DataSource dataSource) {
        this.ledger = ledger;
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public long prepare(SeckillPromotionPrepareCommand command) {
        String campaignRef = "activity:" + command.activityId();
        String idemKey = idemKey(command.activityId(), command.externalAllocationId());
        long allocationId = ledger.allocateToSeckill(command.skuId(), command.quantity(),
                campaignRef, idemKey);
        List<Binding> rows = jdbc.query(
                "SELECT id, sku_id, quantity, campaign_ref, idem_key, activity_id"
                        + " FROM inventory_allocation WHERE id = ?",
                JdbcSeckillAllocationCatalog::binding,
                allocationId);
        if (rows.size() != 1) {
            throw new IllegalStateException("prepared allocation " + allocationId + " disappeared");
        }
        Binding row = rows.get(0);
        if (row.skuId() != command.skuId() || row.quantity() != command.quantity()
                || !campaignRef.equals(row.campaignRef()) || !idemKey.equals(row.idemKey())) {
            throw new SeckillConflictException(
                    "allocation key reused with different campaign facts");
        }
        if (row.activityId() != 0 && row.activityId() != command.activityId()) {
            throw new SeckillConflictException("allocation already belongs to another activity");
        }
        if (row.activityId() == 0) {
            int bound = jdbc.update(
                    "UPDATE inventory_allocation SET activity_id = ?"
                            + " WHERE id = ? AND activity_id IS NULL",
                    command.activityId(), allocationId);
            if (bound != 1) {
                throw new IllegalStateException("allocation activity binding raced");
            }
        }
        return allocationId;
    }

    @Override
    public long resolve(long activityId, long externalAllocationId) {
        List<Binding> rows = jdbc.query(
                "SELECT id, sku_id, quantity, campaign_ref, idem_key, activity_id"
                        + " FROM inventory_allocation WHERE idem_key = ?",
                JdbcSeckillAllocationCatalog::binding,
                idemKey(activityId, externalAllocationId));
        if (rows.isEmpty()) {
            rows = jdbc.query(
                    "SELECT id, sku_id, quantity, campaign_ref, idem_key, activity_id"
                            + " FROM inventory_allocation WHERE idem_key LIKE ?",
                    JdbcSeckillAllocationCatalog::binding,
                    "go-seckill:%:" + externalAllocationId);
        }
        if (rows.isEmpty()) {
            throw new IllegalStateException("seckill allocation mapping is not prepared");
        }
        Binding row = rows.get(0);
        if (row.activityId() != activityId) {
            throw new SeckillConflictException(
                    "seckill allocation belongs to another activity");
        }
        return row.id();
    }

    static String idemKey(long activityId, long externalAllocationId) {
        return "go-seckill:" + activityId + ":" + externalAllocationId;
    }

    private static Binding binding(java.sql.ResultSet rs, int rowNum) throws java.sql.SQLException {
        return new Binding(rs.getLong("id"), rs.getLong("sku_id"),
                rs.getLong("quantity"), rs.getString("campaign_ref"),
                rs.getString("idem_key"),
                rs.getObject("activity_id") == null ? 0 : rs.getLong("activity_id"));
    }

    private record Binding(long id, long skuId, long quantity, String campaignRef,
            String idemKey, long activityId) {
    }
}
