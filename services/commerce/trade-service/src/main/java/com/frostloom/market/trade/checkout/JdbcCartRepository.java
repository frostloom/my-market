package com.frostloom.market.trade.checkout;

import java.util.List;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * JDBC persistence for the buyer's cart.
 *
 * <p>Every command is one transaction: record the client's command key, apply
 * the line change, move the cart's version. Recording the key first is what
 * makes a retry a no-op — the second delivery loses at the unique index before
 * it touches a line — and moving the version in the same transaction is what
 * makes a preview stale the moment the cart changes.
 *
 * <p>The version is bumped even when the line change is a no-op in effect
 * (removing a line that is not there is not one), so the version always means
 * "a command was applied", which is what a preview compares against.
 */
public final class JdbcCartRepository implements CartRepository, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;

    public JdbcCartRepository(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcCartRepository(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
        PlatformTransactionManager manager = new DataSourceTransactionManager(dataSource);
        this.transaction = new TransactionTemplate(manager);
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
    public List<CartLine> linesFor(String subjectId) {
        return jdbc.query(
                "SELECT sku_id, product_id, shop_id, quantity FROM cart_line"
                        + " WHERE subject_id = ? ORDER BY id",
                (rs, rowNum) -> new CartLine(rs.getLong("sku_id"), rs.getLong("product_id"),
                        rs.getLong("shop_id"), rs.getLong("quantity")),
                subjectId);
    }

    @Override
    public long versionFor(String subjectId) {
        List<Long> rows = jdbc.query("SELECT version FROM cart WHERE subject_id = ?",
                (rs, rowNum) -> rs.getLong(1), subjectId);
        return rows.isEmpty() ? 0L : rows.get(0);
    }

    @Override
    public void add(String subjectId, long skuId, long productId, long shopId, int quantity,
            String idemKey) {
        transaction.executeWithoutResult(status -> {
            if (!recordCommand(subjectId, idemKey)) {
                return;
            }
            jdbc.update(
                    "INSERT INTO cart_line (subject_id, sku_id, product_id, shop_id, quantity)"
                            + " VALUES (?, ?, ?, ?, ?) AS incoming"
                            + " ON DUPLICATE KEY UPDATE quantity = cart_line.quantity + incoming.quantity",
                    subjectId, skuId, productId, shopId, quantity);
            bumpVersion(subjectId);
        });
    }

    @Override
    public void setQuantity(String subjectId, long skuId, int quantity) {
        transaction.executeWithoutResult(status -> {
            int changed = quantity == 0
                    ? jdbc.update("DELETE FROM cart_line WHERE subject_id = ? AND sku_id = ?",
                            subjectId, skuId)
                    : jdbc.update("UPDATE cart_line SET quantity = ?"
                            + " WHERE subject_id = ? AND sku_id = ?",
                            quantity, subjectId, skuId);
            if (changed > 0) {
                bumpVersion(subjectId);
            }
        });
    }

    @Override
    public void remove(String subjectId, long skuId) {
        transaction.executeWithoutResult(status -> {
            if (jdbc.update("DELETE FROM cart_line WHERE subject_id = ? AND sku_id = ?",
                    subjectId, skuId) > 0) {
                bumpVersion(subjectId);
            }
        });
    }

    /**
     * Records the client's command key.
     *
     * @return false when the key was already recorded, which means this delivery
     *     is a retry and must change nothing
     */
    private boolean recordCommand(String subjectId, String idemKey) {
        try {
            jdbc.update("INSERT INTO cart_line_command (subject_id, idem_key) VALUES (?, ?)",
                    subjectId, idemKey);
            return true;
        } catch (DuplicateKeyException replayed) {
            return false;
        }
    }

    private void bumpVersion(String subjectId) {
        jdbc.update("INSERT INTO cart (subject_id, version) VALUES (?, 1)"
                + " ON DUPLICATE KEY UPDATE version = version + 1", subjectId);
    }
}
