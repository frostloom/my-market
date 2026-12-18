package com.frostloom.market.content;

import com.frostloom.market.merchant.OptimisticLockException;
import java.sql.PreparedStatement;
import java.sql.Statement;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.Optional;
import java.util.Set;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;

/** JDBC persistence for content columns. */
public final class JdbcContentColumnRepository implements ContentColumnRepository {

    private static final Set<String> STATUSES = Set.of("DRAFT", "PUBLISHED", "HIDDEN");
    private static final String SELECT = "SELECT id, name, slug, description, position, status,"
            + " version FROM content_column";

    private final JdbcTemplate jdbc;

    public JdbcContentColumnRepository(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public List<Column> columns(boolean publishedOnly) {
        String sql = SELECT + (publishedOnly ? " WHERE status = 'PUBLISHED'" : "")
                + " ORDER BY position, id";
        return jdbc.query(sql, (rs, rowNum) -> column(rs));
    }

    @Override
    public Optional<Column> find(long columnId) {
        return jdbc.query(SELECT + " WHERE id = ?", (rs, rowNum) -> column(rs), columnId)
                .stream().findFirst();
    }

    @Override
    public Column create(CreateColumn command) {
        validate(command.name(), command.slug(), command.description());
        if (!STATUSES.contains(command.status())) {
            throw new IllegalArgumentException("status must be DRAFT, PUBLISHED or HIDDEN");
        }
        try {
            KeyHolder keys = new GeneratedKeyHolder();
            jdbc.update(connection -> {
                PreparedStatement statement = connection.prepareStatement(
                        "INSERT INTO content_column (name, slug, description, position, status, version)"
                                + " VALUES (?, ?, ?, ?, ?, 1)",
                        Statement.RETURN_GENERATED_KEYS);
                statement.setString(1, command.name().trim());
                statement.setString(2, command.slug().trim());
                statement.setString(3, clean(command.description()));
                statement.setInt(4, command.position());
                statement.setString(5, command.status());
                return statement;
            }, keys);
            Number id = keys.getKey();
            if (id == null) {
                throw new IllegalStateException("column insert assigned no id");
            }
            return find(id.longValue()).orElseThrow();
        } catch (DuplicateKeyException duplicate) {
            throw new IllegalArgumentException("slug " + command.slug() + " is already used");
        }
    }

    @Override
    public Column update(long columnId, UpdateColumn command, long expectedVersion) {
        validate(command.name(), command.slug(), command.description());
        Column current = find(columnId)
                .orElseThrow(() -> new NoSuchElementException("unknown column " + columnId));
        if (current.version() != expectedVersion) {
            throw new OptimisticLockException("column " + columnId + " is at version "
                    + current.version() + ", editor saw " + expectedVersion);
        }
        try {
            int moved = jdbc.update("UPDATE content_column SET name = ?, slug = ?, description = ?,"
                            + " position = ?, version = version + 1"
                            + " WHERE id = ? AND version = ?",
                    command.name().trim(), command.slug().trim(), clean(command.description()),
                    command.position(), columnId, expectedVersion);
            if (moved == 0) {
                throw new OptimisticLockException("column " + columnId
                        + " changed while saving at version " + expectedVersion);
            }
        } catch (DuplicateKeyException duplicate) {
            throw new IllegalArgumentException("slug " + command.slug() + " is already used");
        }
        return find(columnId).orElseThrow();
    }

    @Override
    public Column changeStatus(long columnId, String status, long expectedVersion) {
        if (status == null || !STATUSES.contains(status)) {
            throw new IllegalArgumentException("status must be DRAFT, PUBLISHED or HIDDEN");
        }
        Column current = find(columnId)
                .orElseThrow(() -> new NoSuchElementException("unknown column " + columnId));
        if (current.version() != expectedVersion) {
            throw new OptimisticLockException("column " + columnId + " is at version "
                    + current.version() + ", editor saw " + expectedVersion);
        }
        int moved = jdbc.update("UPDATE content_column SET status = ?, version = version + 1"
                        + " WHERE id = ? AND version = ?",
                status, columnId, expectedVersion);
        if (moved == 0) {
            throw new OptimisticLockException("column " + columnId + " changed while updating status");
        }
        return find(columnId).orElseThrow();
    }

    @Override
    public Column assignProduct(long columnId, long productId, int position) {
        Column column = find(columnId)
                .orElseThrow(() -> new NoSuchElementException("unknown column " + columnId));
        try {
            jdbc.update("INSERT INTO content_column_product (column_id, product_id, position)"
                    + " VALUES (?, ?, ?)", columnId, productId, position);
        } catch (DuplicateKeyException replay) {
            jdbc.update("UPDATE content_column_product SET position = ?"
                    + " WHERE column_id = ? AND product_id = ?", position, columnId, productId);
        }
        return column;
    }

    @Override
    public void removeProduct(long columnId, long productId) {
        find(columnId).orElseThrow(() -> new NoSuchElementException("unknown column " + columnId));
        jdbc.update("DELETE FROM content_column_product WHERE column_id = ? AND product_id = ?",
                columnId, productId);
    }

    @Override
    public List<Long> productIds(long columnId) {
        return jdbc.query(
                "SELECT product_id FROM content_column_product WHERE column_id = ?"
                        + " ORDER BY position, product_id",
                (rs, rowNum) -> rs.getLong("product_id"), columnId);
    }

    private static Column column(java.sql.ResultSet rs) throws java.sql.SQLException {
        return new Column(rs.getLong("id"), rs.getString("name"), rs.getString("slug"),
                rs.getString("description"), rs.getInt("position"), rs.getString("status"),
                rs.getLong("version"));
    }

    private static void validate(String name, String slug, String description) {
        if (name == null || name.isBlank() || name.trim().length() > 128) {
            throw new IllegalArgumentException("name is required and at most 128 characters");
        }
        if (slug == null || slug.isBlank()
                || !slug.trim().matches("[a-z0-9][a-z0-9-]{0,63}")) {
            throw new IllegalArgumentException(
                    "slug must be 1-64 lowercase letters, digits or hyphens");
        }
        if (description != null && description.trim().length() > 255) {
            throw new IllegalArgumentException("description must be at most 255 characters");
        }
    }

    private static String clean(String value) {
        return value == null ? "" : value.trim();
    }
}
