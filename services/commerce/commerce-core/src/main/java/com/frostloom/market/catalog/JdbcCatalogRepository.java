package com.frostloom.market.catalog;

import com.frostloom.market.merchant.OptimisticLockException;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;

/**
 * JDBC persistence for products.
 *
 * <p>A save is an insert for a new draft and a version-guarded update for an
 * existing product: {@code WHERE id = ? AND version = ?}. Two reviewers who
 * read the same version must not both publish, and the zero-row update is what
 * refuses the second — a plain overwrite would let the later write silently
 * erase the earlier one.
 *
 * <p>{@link #sellableOffer} is the read Trade calls before reserving stock. It
 * returns a row only for a published product with a price, and the price is the
 * newest version: an offer is what the merchant has published now, not a
 * version the caller remembers.
 */
public final class JdbcCatalogRepository implements CatalogRepository, AutoCloseable {

    private final JdbcTemplate jdbc;

    public JdbcCatalogRepository(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcCatalogRepository(DataSource dataSource) {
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
    public boolean isMember(String subjectId, long shopId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM shop_membership WHERE subject_id = ? AND shop_id = ?",
                Integer.class, subjectId, shopId);
        return count != null && count > 0;
    }

    @Override
    public boolean shopExists(long shopId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM shop WHERE id = ?", Integer.class, shopId);
        return count != null && count > 0;
    }

    /**
     * Stores a product.
     *
     * <p>A new product (id 0) is inserted and its assigned id returned. An
     * existing one carries the version it is being moved <em>to</em> — the
     * application service computes {@code current + 1} — so the update is
     * guarded on the row still being at {@code version - 1}. Two callers who
     * both read version 1 both write 2; the first moves the row to 2 and the
     * second matches no row and is refused rather than silently winning.
     */
    @Override
    public Product save(Product product) {
        if (product.id() == 0L) {
            return insert(product);
        }
        if (product.version() <= 1L) {
            throw new IllegalArgumentException(
                    "a product update must name the version it moves to, was " + product.version());
        }
        int moved = jdbc.update(
                "UPDATE product SET name = ?, spec = ?, ai_product = ?, entitlement_plan_ref = ?,"
                        + " entitlement_kind = ?, status = ?, version = ?, images_json = ?,"
                        + " attributes_json = ?, category = ? WHERE id = ? AND version = ?",
                product.name(), product.spec(), product.aiProduct(), product.entitlementPlanRef(),
                product.entitlementKind().name(), product.status().name(), product.version(),
                ProductDetailsJson.encodeImages(product.images()),
                ProductDetailsJson.encodeAttributes(product.attributes()),
                product.category(), product.id(), product.version() - 1);
        if (moved == 0) {
            throw new OptimisticLockException("product " + product.id() + " is not at version "
                    + (product.version() - 1));
        }
        return product;
    }

    private Product insert(Product product) {
        KeyHolder keys = new GeneratedKeyHolder();
        jdbc.update(connection -> {
            PreparedStatement statement = connection.prepareStatement(
                    "INSERT INTO product (shop_id, name, spec, ai_product, entitlement_plan_ref,"
                            + " entitlement_kind, status, version, images_json, attributes_json,"
                            + " category) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                    Statement.RETURN_GENERATED_KEYS);
            statement.setLong(1, product.shopId());
            statement.setString(2, product.name());
            statement.setString(3, product.spec());
            statement.setBoolean(4, product.aiProduct());
            statement.setString(5, product.entitlementPlanRef());
            statement.setString(6, product.entitlementKind().name());
            statement.setString(7, product.status().name());
            statement.setLong(8, product.version());
            statement.setString(9, ProductDetailsJson.encodeImages(product.images()));
            statement.setString(10, ProductDetailsJson.encodeAttributes(product.attributes()));
            statement.setString(11, product.category());
            return statement;
        }, keys);
        Number id = keys.getKey();
        if (id == null) {
            throw new IllegalStateException("the insert assigned no product id");
        }
        return new Product(id.longValue(), product.shopId(), product.name(), product.spec(),
                product.aiProduct(), product.entitlementPlanRef(), product.entitlementKind(),
                product.status(), product.version(), product.images(), product.attributes(),
                product.category());
    }

    @Override
    public Optional<Product> findById(long id) {
        List<Product> rows = jdbc.query(
                "SELECT id, shop_id, name, spec, ai_product, entitlement_plan_ref,"
                        + " entitlement_kind, status, version, images_json, attributes_json, category"
                        + " FROM product WHERE id = ?",
                (rs, rowNum) -> productRow(rs), id);
        return rows.stream().findFirst();
    }

    @Override
    public int countProductsFor(long shopId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM product WHERE shop_id = ?", Integer.class, shopId);
        return count == null ? 0 : count;
    }

    /**
     * One shop's products, oldest first.
     *
     * <p>Ordered by id, not creation time: the id is assigned by the insert and
     * is the order the merchant created them in, while two rows in one second
     * would sort ambiguously by timestamp.
     */
    @Override
    public List<Product> findByShop(long shopId) {
        return jdbc.query(
                "SELECT id, shop_id, name, spec, ai_product, entitlement_plan_ref,"
                        + " entitlement_kind, status, version, images_json, attributes_json, category"
                        + " FROM product WHERE shop_id = ? ORDER BY id",
                (rs, rowNum) -> productRow(rs), shopId);
    }

    @Override
    public List<Product> findByStatus(ProductStatus status) {
        return jdbc.query(
                "SELECT id, shop_id, name, spec, ai_product, entitlement_plan_ref,"
                        + " entitlement_kind, status, version, images_json, attributes_json, category"
                        + " FROM product WHERE status = ? ORDER BY id",
                (rs, rowNum) -> productRow(rs), status.name());
    }

    @Override
    public List<Product> findAll() {
        return jdbc.query(
                "SELECT id, shop_id, name, spec, ai_product, entitlement_plan_ref,"
                        + " entitlement_kind, status, version, images_json, attributes_json, category"
                        + " FROM product ORDER BY id",
                (rs, rowNum) -> productRow(rs));
    }

    private static Product productRow(ResultSet rs) throws SQLException {
        return new Product(rs.getLong("id"), rs.getLong("shop_id"), rs.getString("name"),
                rs.getString("spec"), rs.getBoolean("ai_product"),
                rs.getString("entitlement_plan_ref"),
                EntitlementKind.valueOf(rs.getString("entitlement_kind")),
                ProductStatus.valueOf(rs.getString("status")), rs.getLong("version"),
                ProductDetailsJson.decodeImages(rs.getString("images_json")),
                ProductDetailsJson.decodeAttributes(rs.getString("attributes_json")),
                rs.getString("category"));
    }

    /**
     * The offer Trade may order from.
     *
     * <p>This release sells one product as one SKU, so the SKU argument must
     * name the product; a SKU that does not is not sellable here. The price is
     * the newest version, and a product with no price row is not an offer.
     */
    @Override
    public Optional<SellableOfferSnapshot> sellableOffer(long productId, long skuId) {
        if (skuId != productId) {
            return Optional.empty();
        }
        List<SellableOfferSnapshot> rows = jdbc.query(
                "SELECT p.id, p.entitlement_plan_ref, p.entitlement_kind, sp.price_cents"
                        + " FROM product p"
                        + " JOIN sku_price sp ON sp.sku_id = p.id"
                        + " JOIN (SELECT sku_id, MAX(version) AS latest FROM sku_price"
                        + "       GROUP BY sku_id) newest"
                        + "   ON newest.sku_id = sp.sku_id AND newest.latest = sp.version"
                        + " WHERE p.id = ? AND p.status = 'PUBLISHED'",
                (rs, rowNum) -> new SellableOfferSnapshot(rs.getLong("id"), rs.getLong("id"),
                        rs.getLong("price_cents"), rs.getString("entitlement_plan_ref"),
                        EntitlementKind.valueOf(rs.getString("entitlement_kind"))),
                productId);
        return rows.stream().findFirst();
    }
}
