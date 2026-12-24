package com.frostloom.market.catalog;

import com.frostloom.market.merchant.OptimisticLockException;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.List;
import java.util.Optional;
import java.util.UUID;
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
        long productId = id.longValue();
        // The default SKU reuses the product id so price and inventory rows keyed
        // by sku_id keep addressing the base offer.
        jdbc.update("INSERT INTO product_sku (sku_id, product_id, variant_key, name, spec,"
                        + " attributes_json, sort_order) VALUES (?, ?, 'default', '默认规格', ?, '{}', 0)",
                productId, productId, product.spec());
        return new Product(productId, product.shopId(), product.name(), product.spec(),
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
     * <p>The SKU must belong to the product. Legacy rows without a product_sku
     * record still fall back to sku_id = product_id, so the migration backfill
     * and test fixtures that predate variants both remain sellable. The price is
     * the newest version, and a product with no price row is not an offer.
     */
    @Override
    public Optional<SellableOfferSnapshot> sellableOffer(long productId, long skuId) {
        if (productId <= 0 || skuId <= 0) {
            return Optional.empty();
        }
        List<SellableOfferSnapshot> rows = jdbc.query(
                "SELECT p.id, ps.sku_id, sp.price_cents, p.entitlement_plan_ref,"
                        + " p.entitlement_kind"
                        + " FROM product p"
                        + " JOIN product_sku ps ON ps.product_id = p.id AND ps.sku_id = ?"
                        + " JOIN sku_price sp ON sp.sku_id = ps.sku_id"
                        + " JOIN (SELECT sku_id, MAX(version) AS latest FROM sku_price"
                        + "       GROUP BY sku_id) newest"
                        + "   ON newest.sku_id = sp.sku_id AND newest.latest = sp.version"
                        + " WHERE p.id = ? AND p.status = 'PUBLISHED'"
                        + " UNION ALL"
                        + " SELECT p.id, p.id, sp.price_cents, p.entitlement_plan_ref,"
                        + " p.entitlement_kind"
                        + " FROM product p"
                        + " JOIN sku_price sp ON sp.sku_id = p.id"
                        + " JOIN (SELECT sku_id, MAX(version) AS latest FROM sku_price"
                        + "       GROUP BY sku_id) newest"
                        + "   ON newest.sku_id = sp.sku_id AND newest.latest = sp.version"
                        + " WHERE p.id = ? AND p.status = 'PUBLISHED' AND ? = p.id"
                        + "   AND NOT EXISTS (SELECT 1 FROM product_sku x WHERE x.product_id = p.id)",
                (rs, rowNum) -> new SellableOfferSnapshot(rs.getLong("id"), rs.getLong("sku_id"),
                        rs.getLong("price_cents"), rs.getString("entitlement_plan_ref"),
                        EntitlementKind.valueOf(rs.getString("entitlement_kind"))),
                skuId, productId, productId, skuId);
        return rows.stream().findFirst();
    }

    @Override
    public List<ProductVariant> variantsFor(long productId) {
        return jdbc.query(
                "SELECT sku_id, product_id, variant_key, name, spec, attributes_json, sort_order"
                        + " FROM product_sku WHERE product_id = ? ORDER BY sort_order, sku_id",
                (rs, rowNum) -> new ProductVariant(rs.getLong("sku_id"),
                        rs.getLong("product_id"), rs.getString("variant_key"),
                        rs.getString("name"), rs.getString("spec"),
                        ProductDetailsJson.decodeAttributes(rs.getString("attributes_json")),
                        rs.getInt("sort_order")),
                productId);
    }

    @Override
    public ProductVariant saveVariant(long productId, ProductVariantCommand command) {
        String key = command.variantKey() == null
                ? "v-" + UUID.randomUUID() : command.variantKey();
        KeyHolder keys = new GeneratedKeyHolder();
        jdbc.update(connection -> {
            PreparedStatement statement = connection.prepareStatement(
                    "INSERT INTO product_sku (product_id, variant_key, name, spec,"
                            + " attributes_json, sort_order) VALUES (?, ?, ?, ?, ?, ?)",
                    Statement.RETURN_GENERATED_KEYS);
            statement.setLong(1, productId);
            statement.setString(2, key);
            statement.setString(3, command.name());
            statement.setString(4, command.spec());
            statement.setString(5, ProductDetailsJson.encodeAttributes(command.attributes()));
            statement.setInt(6, command.sortOrder());
            return statement;
        }, keys);
        Number skuId = keys.getKey();
        if (skuId == null) {
            throw new IllegalStateException("the variant insert assigned no SKU id");
        }
        return new ProductVariant(skuId.longValue(), productId, key, command.name(),
                command.spec(), command.attributes(), command.sortOrder());
    }
}
