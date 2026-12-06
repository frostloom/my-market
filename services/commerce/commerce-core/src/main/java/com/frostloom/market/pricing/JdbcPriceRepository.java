package com.frostloom.market.pricing;

import com.frostloom.market.merchant.OptimisticLockException;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * JDBC persistence for versioned SKU prices.
 *
 * <p>A price is never overwritten in place: publishing appends the next version
 * and the publisher must name the version they read. The expected version is
 * checked against the stored maximum and the insert's primary key is what makes
 * the check atomic — two publishers who both read version N race for version
 * N+1, and the loser gets a duplicate key rather than silently replacing the
 * winner's price.
 *
 * <p>The check is repeated as a query before the insert only to produce a
 * readable refusal; the unique key is what actually decides.
 */
public final class JdbcPriceRepository implements PriceRepository, AutoCloseable {

    private final JdbcTemplate jdbc;

    public JdbcPriceRepository(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcPriceRepository(DataSource dataSource) {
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
    public long currentVersion(long skuId) {
        Long version = jdbc.queryForObject(
                "SELECT COALESCE(MAX(version), 0) FROM sku_price WHERE sku_id = ?", Long.class, skuId);
        return version == null ? 0L : version;
    }

    @Override
    public long publish(long skuId, long priceCents, long expectedVersion) {
        long current = currentVersion(skuId);
        if (current != expectedVersion) {
            throw new OptimisticLockException("sku " + skuId + " is at price version " + current
                    + ", publisher saw " + expectedVersion);
        }
        long next = current + 1;
        try {
            jdbc.update("INSERT INTO sku_price (sku_id, version, price_cents) VALUES (?, ?, ?)",
                    skuId, next, priceCents);
        } catch (DuplicateKeyException raced) {
            // Another publisher appended the same version between the check and
            // the insert. Its price is the one that stands.
            throw new OptimisticLockException("sku " + skuId + " price version " + next
                    + " was published concurrently");
        }
        return next;
    }

    @Override
    public Optional<Long> priceOf(long skuId) {
        List<Long> rows = jdbc.query(
                "SELECT price_cents FROM sku_price WHERE sku_id = ?"
                        + " ORDER BY version DESC LIMIT 1",
                (rs, rowNum) -> rs.getLong(1), skuId);
        return rows.stream().findFirst();
    }
}
