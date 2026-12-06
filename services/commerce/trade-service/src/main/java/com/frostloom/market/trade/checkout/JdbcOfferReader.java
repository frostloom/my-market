package com.frostloom.market.trade.checkout;

import com.frostloom.market.catalog.EntitlementKind;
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

    private static final String OFFER_SQL = "SELECT p.id, p.entitlement_plan_ref,"
            + " p.entitlement_kind, sp.price_cents"
            + " FROM commerce.product p"
            + " JOIN commerce.sku_price sp ON sp.sku_id = p.id"
            + " JOIN (SELECT sku_id, MAX(version) AS latest FROM commerce.sku_price"
            + "       GROUP BY sku_id) newest"
            + "   ON newest.sku_id = sp.sku_id AND newest.latest = sp.version"
            + " WHERE p.id = ? AND p.status = 'PUBLISHED'";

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
        List<String> rows = jdbc.query("SELECT name FROM commerce.product WHERE id = ?",
                (rs, rowNum) -> rs.getString(1), skuId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<SellableOfferSnapshot> offerFor(long skuId) {
        List<SellableOfferSnapshot> rows = jdbc.query(OFFER_SQL,
                (rs, rowNum) -> new SellableOfferSnapshot(rs.getLong("id"), rs.getLong("id"),
                        rs.getLong("price_cents"), rs.getString("entitlement_plan_ref"),
                        EntitlementKind.valueOf(rs.getString("entitlement_kind"))),
                skuId);
        return rows.stream().findFirst();
    }
}
