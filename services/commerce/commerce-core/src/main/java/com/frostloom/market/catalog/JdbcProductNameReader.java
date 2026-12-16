package com.frostloom.market.catalog;

import java.util.Collection;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * JDBC product-label reads for consumers holding the read-only catalog grant.
 *
 * <p>Queries only the catalog's own {@code product} table. Callers keep their
 * own snapshots and supply referenced product ids, so a caller never joins
 * another authority's table.
 */
public final class JdbcProductNameReader implements ProductNameReader {

    private final JdbcTemplate jdbc;

    public JdbcProductNameReader(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public Optional<String> nameOf(long productId) {
        return Optional.ofNullable(namesOf(List.of(productId)).get(productId));
    }

    @Override
    public Map<Long, String> namesOf(Collection<Long> productIds) {
        List<Long> ids = productIds.stream()
                .filter(id -> id != null && id > 0)
                .distinct()
                .toList();
        if (ids.isEmpty()) {
            return Map.of();
        }
        String placeholders = String.join(",", java.util.Collections.nCopies(ids.size(), "?"));
        Map<Long, String> names = new LinkedHashMap<>();
        jdbc.query("SELECT id, name FROM commerce.product WHERE id IN (" + placeholders + ")",
                rs -> {
                    names.put(rs.getLong("id"), rs.getString("name"));
                }, ids.toArray());
        return names;
    }
}
