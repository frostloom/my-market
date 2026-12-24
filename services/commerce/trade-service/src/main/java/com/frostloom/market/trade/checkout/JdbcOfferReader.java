package com.frostloom.market.trade.checkout;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.ProductDetailsJson;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * Reads the catalog's published offer for a SKU.
 *
 * <p>The catalog is another module's authority, so this is a read, not a join
 * the schema owns: the {@code trade} account holds {@code SELECT} on exactly
 * {@code product} and {@code sku_price} and nothing else there. A published
 * product with a price is an offer; anything else is empty, and the preview
 * refuses it rather than guessing a price.
 *
 * <p>This release sells one product as one SKU, so the SKU id is the product
 * id. The price is the newest version, read by {@code MAX(version)} rather than
 * by a version the caller supplies: the offer is what the merchant has
 * published now.
 */
public final class JdbcOfferReader implements OfferReader, AutoCloseable {

    private static final String OFFER_SQL = "SELECT p.id, ps.sku_id, p.entitlement_plan_ref,"
            + " p.entitlement_kind, sp.price_cents"
            + " FROM commerce.product p"
            + " JOIN commerce.product_sku ps ON ps.product_id = p.id AND ps.sku_id = ?"
            + " JOIN commerce.sku_price sp ON sp.sku_id = ps.sku_id"
            + " JOIN (SELECT sku_id, MAX(version) AS latest FROM commerce.sku_price"
            + "       GROUP BY sku_id) newest"
            + "   ON newest.sku_id = sp.sku_id AND newest.latest = sp.version"
            + " WHERE p.status = 'PUBLISHED'"
            + " UNION ALL"
            + " SELECT p.id, p.id, p.entitlement_plan_ref, p.entitlement_kind, sp.price_cents"
            + " FROM commerce.product p"
            + " JOIN commerce.sku_price sp ON sp.sku_id = p.id"
            + " JOIN (SELECT sku_id, MAX(version) AS latest FROM commerce.sku_price"
            + "       GROUP BY sku_id) newest"
            + "   ON newest.sku_id = sp.sku_id AND newest.latest = sp.version"
            + " WHERE p.status = 'PUBLISHED' AND p.id = ?"
            + "   AND NOT EXISTS (SELECT 1 FROM commerce.product_sku x WHERE x.product_id = p.id)";

    private static final String CATALOGUE_SELECT = "SELECT p.id,"
            + " COALESCE(pv.sku_id, p.id) AS sku_id, p.shop_id,"
            + " COALESCE(s.merchant_id, 0) AS merchant_id,"
            + " COALESCE(s.name, '') AS shop_name, p.name, p.spec, p.ai_product,"
            + " p.entitlement_kind, p.entitlement_plan_ref, p.version AS product_version,"
            + " p.images_json, p.attributes_json, p.category,"
            + " sp.version AS price_version, sp.price_cents,"
            + " COALESCE(l.ordinary_available, 0) AS available_stock"
            + " FROM commerce.product p"
            + " LEFT JOIN commerce.product_sku pv ON pv.product_id = p.id"
            + "   AND pv.sku_id = (SELECT MIN(x.sku_id) FROM commerce.product_sku x"
            + "                    WHERE x.product_id = p.id)"
            + " JOIN commerce.sku_price sp ON sp.sku_id = COALESCE(pv.sku_id, p.id)"
            + " JOIN (SELECT sku_id, MAX(version) AS latest FROM commerce.sku_price"
            + "       GROUP BY sku_id) newest"
            + "   ON newest.sku_id = sp.sku_id AND newest.latest = sp.version"
            + " LEFT JOIN commerce.shop s ON s.id = p.shop_id"
            + " LEFT JOIN inventory_ledger l ON l.sku_id = COALESCE(pv.sku_id, p.id)"
            + " WHERE p.status = 'PUBLISHED'";

    private final JdbcTemplate jdbc;

    public JdbcOfferReader(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcOfferReader(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own.
    }

    @Override
    public Optional<String> nameFor(long skuId) {
        List<String> rows = jdbc.query(
                "SELECT p.name, COALESCE(ps.name, '') AS variant_name"
                        + " FROM commerce.product p"
                        + " LEFT JOIN commerce.product_sku ps"
                        + "   ON ps.product_id = p.id AND ps.sku_id = ?"
                        + " WHERE p.id = COALESCE((SELECT product_id FROM commerce.product_sku"
                        + "                        WHERE sku_id = ?), ?)",
                (rs, rowNum) -> {
                    String base = rs.getString("name");
                    String variant = rs.getString("variant_name");
                    if (variant == null || variant.isBlank() || variant.equals("默认规格")) {
                        return base;
                    }
                    return base + " · " + variant;
                }, skuId, skuId, skuId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<SellableOfferSnapshot> offerFor(long skuId) {
        List<SellableOfferSnapshot> rows = jdbc.query(OFFER_SQL,
                (rs, rowNum) -> new SellableOfferSnapshot(rs.getLong("id"),
                        rs.getLong("sku_id"), rs.getLong("price_cents"),
                        rs.getString("entitlement_plan_ref"),
                        EntitlementKind.valueOf(rs.getString("entitlement_kind"))),
                skuId, skuId);
        return rows.stream().findFirst();
    }

    @Override
    public List<CatalogueVariant> variantsFor(long productId) {
        return jdbc.query(
                "SELECT ps.sku_id, ps.name, ps.spec, ps.attributes_json, ps.sort_order,"
                        + " sp.price_cents, sp.version AS price_version,"
                        + " COALESCE(l.ordinary_available, 0) AS available_stock"
                        + " FROM commerce.product_sku ps"
                        + " JOIN commerce.sku_price sp ON sp.sku_id = ps.sku_id"
                        + " JOIN (SELECT sku_id, MAX(version) AS latest FROM commerce.sku_price"
                        + "       GROUP BY sku_id) newest"
                        + "   ON newest.sku_id = sp.sku_id AND newest.latest = sp.version"
                        + " LEFT JOIN inventory_ledger l ON l.sku_id = ps.sku_id"
                        + " WHERE ps.product_id = ? ORDER BY ps.sort_order, ps.sku_id",
                (rs, rowNum) -> new CatalogueVariant(rs.getLong("sku_id"),
                        rs.getString("name"), rs.getString("spec"),
                        ProductDetailsJson.decodeAttributes(rs.getString("attributes_json")),
                        rs.getLong("price_cents"), rs.getLong("price_version"),
                        rs.getLong("available_stock"), rs.getInt("sort_order")),
                productId);
    }

    /**
     * Every published product that has a price, newest price version.
     *
     * <p>The same rule as {@link #offerFor}: a published product with a price
     * is an offer, and the price is the newest version. A draft, a delisted
     * product or one with no price row is not in the list — the catalogue page
     * must not show something the preview will refuse.
     */
    @Override
    public List<CatalogueEntry> sellable() {
        return jdbc.query(CATALOGUE_SELECT + " ORDER BY p.id", (rs, rowNum) -> catalogueEntry(rs));
    }

    @Override
    public Optional<CatalogueEntry> sellable(long productId) {
        return jdbc.query(CATALOGUE_SELECT + " AND p.id = ?",
                (rs, rowNum) -> catalogueEntry(rs), productId).stream().findFirst();
    }

    private static CatalogueEntry catalogueEntry(java.sql.ResultSet rs) throws java.sql.SQLException {
        return new CatalogueEntry(rs.getLong("id"), rs.getLong("sku_id"), rs.getLong("shop_id"),
                rs.getLong("merchant_id"), rs.getString("shop_name"), rs.getString("name"), rs.getString("spec"),
                rs.getBoolean("ai_product"),
                EntitlementKind.valueOf(rs.getString("entitlement_kind")),
                rs.getString("entitlement_plan_ref"), rs.getLong("price_cents"),
                rs.getLong("price_version"), rs.getLong("available_stock"),
                rs.getLong("product_version"),
                ProductDetailsJson.decodeImages(rs.getString("images_json")),
                ProductDetailsJson.decodeAttributes(rs.getString("attributes_json")),
                rs.getString("category"));
    }
}
