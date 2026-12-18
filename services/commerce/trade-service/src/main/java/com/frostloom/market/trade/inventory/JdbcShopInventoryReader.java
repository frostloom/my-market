package com.frostloom.market.trade.inventory;

import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/** Reads trade inventory joined to the catalog product row that owns the SKU. */
public final class JdbcShopInventoryReader implements ShopInventoryReader {

    private static final String STOCK_SELECT = "SELECT l.sku_id, p.id AS product_id, p.shop_id,"
            + " p.name, p.status, l.ordinary_available, l.seckill_allocated, l.order_reserved,"
            + " l.sold, l.returned, l.traceable_total, l.version"
            + " FROM inventory_ledger l"
            + " JOIN commerce.product p ON p.id = l.sku_id";

    private final JdbcTemplate jdbc;

    public JdbcShopInventoryReader(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public List<StockRow> stockForShop(long shopId) {
        return jdbc.query(STOCK_SELECT + " WHERE p.shop_id = ? ORDER BY l.sku_id",
                (rs, rowNum) -> stock(rs), shopId);
    }

    @Override
    public Optional<StockRow> stockForSku(long shopId, long skuId) {
        return jdbc.query(STOCK_SELECT + " WHERE p.shop_id = ? AND l.sku_id = ?",
                (rs, rowNum) -> stock(rs), shopId, skuId).stream().findFirst();
    }

    @Override
    public List<MovementRow> movements(long shopId, long skuId, int limit) {
        Integer owned = jdbc.queryForObject(
                "SELECT COUNT(*) FROM commerce.product WHERE id = ? AND shop_id = ?",
                Integer.class, skuId, shopId);
        if (owned == null || owned == 0) {
            return List.of();
        }
        int capped = Math.max(1, Math.min(limit, 500));
        return jdbc.query(
                "SELECT id, movement_kind, sku_id, quantity, idem_key, reference_id, created_at"
                        + " FROM inventory_movement WHERE sku_id = ? ORDER BY id DESC LIMIT ?",
                (rs, rowNum) -> new MovementRow(rs.getLong("id"),
                        rs.getString("movement_kind"), rs.getLong("sku_id"),
                        rs.getLong("quantity"), rs.getString("idem_key"),
                        rs.getObject("reference_id") == null ? null : rs.getLong("reference_id"),
                        rs.getTimestamp("created_at").toInstant().toString()),
                skuId, capped);
    }

    private static StockRow stock(java.sql.ResultSet rs) throws java.sql.SQLException {
        return new StockRow(rs.getLong("sku_id"), rs.getLong("product_id"),
                rs.getLong("shop_id"), rs.getString("name"), rs.getString("status"),
                rs.getLong("ordinary_available"), rs.getLong("seckill_allocated"),
                rs.getLong("order_reserved"), rs.getLong("sold"), rs.getLong("returned"),
                rs.getLong("traceable_total"), rs.getLong("version"));
    }
}
