package com.frostloom.market.content;

import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/** Reads published offer cards for assigned column products. */
public final class JdbcContentProductReader implements ContentProductReader {

    private final JdbcTemplate jdbc;

    public JdbcContentProductReader(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public List<ProductCard> cards(List<Long> productIds) {
        if (productIds == null || productIds.isEmpty()) {
            return List.of();
        }
        String placeholders = String.join(",", productIds.stream().map(id -> "?").toList());
        Map<Long, ProductCard> byId = new LinkedHashMap<>();
        jdbc.query("SELECT p.id, p.shop_id, COALESCE(s.merchant_id, 0) AS merchant_id,"
                        + " COALESCE(s.name, '') AS shop_name, p.name, p.spec, p.ai_product,"
                        + " p.entitlement_kind, p.entitlement_plan_ref, p.version AS product_version,"
                        + " sp.version AS price_version, sp.price_cents"
                        + " FROM product p"
                        + " JOIN sku_price sp ON sp.sku_id = p.id"
                        + " JOIN (SELECT sku_id, MAX(version) AS latest FROM sku_price GROUP BY sku_id) newest"
                        + "   ON newest.sku_id = sp.sku_id AND newest.latest = sp.version"
                        + " LEFT JOIN shop s ON s.id = p.shop_id"
                        + " WHERE p.status = 'PUBLISHED' AND p.id IN (" + placeholders + ")",
                rs -> {
                    long id = rs.getLong("id");
                    byId.put(id, new ProductCard(id, rs.getLong("shop_id"),
                            rs.getLong("merchant_id"), rs.getString("shop_name"),
                            rs.getString("name"), rs.getString("spec"), rs.getBoolean("ai_product"),
                            rs.getString("entitlement_kind"), rs.getString("entitlement_plan_ref"),
                            rs.getLong("price_cents"), rs.getLong("price_version"),
                            rs.getLong("product_version")));
                },
                productIds.toArray());
        List<ProductCard> ordered = new ArrayList<>();
        for (Long id : productIds) {
            ProductCard card = byId.get(id);
            if (card != null) {
                ordered.add(card);
            }
        }
        return ordered;
    }
}
