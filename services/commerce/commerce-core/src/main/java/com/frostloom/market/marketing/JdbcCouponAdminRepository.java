package com.frostloom.market.marketing;

import java.sql.PreparedStatement;
import java.sql.Statement;
import java.sql.Timestamp;
import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.Set;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;

/** JDBC administration over the Commerce-owned coupon tables. */
public final class JdbcCouponAdminRepository implements CouponAdminRepository {

    private static final Set<String> TEMPLATE_STATUSES = Set.of("ACTIVE", "STOPPED");
    private static final Set<String> INSTANCE_STATUSES =
            Set.of("AVAILABLE", "LOCKED", "REDEEMED", "EXPIRED", "VOIDED");

    private final JdbcTemplate jdbc;

    public JdbcCouponAdminRepository(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    public JdbcCouponAdminRepository(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    @Override
    public List<Template> templates() {
        return jdbc.query(
                "SELECT id, name, discount_cents, per_subject_limit, total_budget, claimed,"
                        + " valid_from, valid_until, status, compensable"
                        + " FROM coupon_template ORDER BY id DESC",
                (rs, rowNum) -> template(rs));
    }

    @Override
    public Template template(long templateId) {
        return jdbc.query(
                "SELECT id, name, discount_cents, per_subject_limit, total_budget, claimed,"
                        + " valid_from, valid_until, status, compensable"
                        + " FROM coupon_template WHERE id = ?",
                (rs, rowNum) -> template(rs), templateId).stream().findFirst()
                .orElseThrow(() -> new NoSuchElementException("unknown coupon template " + templateId));
    }

    @Override
    public long createTemplate(CreateTemplate command) {
        if (command.name() == null || command.name().isBlank()) {
            throw new IllegalArgumentException("name is required");
        }
        String name = command.name().trim();
        if (name.length() > 128) {
            throw new IllegalArgumentException("name must be at most 128 characters");
        }
        if (command.discountCents() < 0) {
            throw new IllegalArgumentException("discountCents must not be negative");
        }
        if (command.perSubjectLimit() <= 0) {
            throw new IllegalArgumentException("perSubjectLimit must be positive");
        }
        if (command.totalBudget() < 0) {
            throw new IllegalArgumentException("totalBudget must not be negative");
        }
        if (command.validFrom() == null || command.validUntil() == null
                || !command.validUntil().isAfter(command.validFrom())) {
            throw new IllegalArgumentException("validUntil must be after validFrom");
        }
        KeyHolder keys = new GeneratedKeyHolder();
        jdbc.update(connection -> {
            PreparedStatement statement = connection.prepareStatement(
                    "INSERT INTO coupon_template (name, discount_cents, per_subject_limit,"
                            + " total_budget, claimed, valid_from, valid_until, status, compensable)"
                            + " VALUES (?, ?, ?, ?, 0, ?, ?, 'ACTIVE', ?)",
                    Statement.RETURN_GENERATED_KEYS);
            statement.setString(1, name);
            statement.setLong(2, command.discountCents());
            statement.setInt(3, command.perSubjectLimit());
            statement.setInt(4, command.totalBudget());
            statement.setTimestamp(5, Timestamp.from(command.validFrom()));
            statement.setTimestamp(6, Timestamp.from(command.validUntil()));
            statement.setBoolean(7, command.compensable());
            return statement;
        }, keys);
        Number id = keys.getKey();
        if (id == null) {
            throw new IllegalStateException("coupon template insert assigned no id");
        }
        return id.longValue();
    }

    @Override
    public Template changeStatus(long templateId, String status) {
        if (status == null || !TEMPLATE_STATUSES.contains(status.trim())) {
            throw new IllegalArgumentException("status must be ACTIVE or STOPPED");
        }
        int moved = jdbc.update("UPDATE coupon_template SET status = ? WHERE id = ?",
                status.trim(), templateId);
        if (moved == 0) {
            throw new NoSuchElementException("unknown coupon template " + templateId);
        }
        return template(templateId);
    }

    @Override
    public List<Instance> instances(Long templateId, String status, int limit) {
        int capped = Math.max(1, Math.min(limit, 500));
        StringBuilder sql = new StringBuilder(
                "SELECT id, template_id, subject_id, status, checkout_id, expires_at, created_at"
                        + " FROM coupon_instance WHERE 1 = 1");
        List<Object> args = new ArrayList<>();
        if (templateId != null) {
            sql.append(" AND template_id = ?");
            args.add(templateId);
        }
        if (status != null && !status.isBlank()) {
            String clean = status.trim();
            if (!INSTANCE_STATUSES.contains(clean)) {
                throw new IllegalArgumentException("unknown coupon instance status: " + status);
            }
            sql.append(" AND status = ?");
            args.add(clean);
        }
        sql.append(" ORDER BY id DESC LIMIT ?");
        args.add(capped);
        return jdbc.query(sql.toString(),
                (rs, rowNum) -> new Instance(rs.getLong("id"), rs.getLong("template_id"),
                        rs.getString("subject_id"), rs.getString("status"),
                        rs.getObject("checkout_id") == null ? null : rs.getLong("checkout_id"),
                        rs.getTimestamp("expires_at").toInstant(),
                        rs.getTimestamp("created_at").toInstant()),
                args.toArray());
    }

    @Override
    public List<LedgerEntry> ledger(long instanceId) {
        return jdbc.query(
                "SELECT id, instance_id, event, checkout_id, operation_id, detail, created_at"
                        + " FROM coupon_ledger WHERE instance_id = ? ORDER BY id",
                (rs, rowNum) -> new LedgerEntry(rs.getLong("id"), rs.getLong("instance_id"),
                        rs.getString("event"),
                        rs.getObject("checkout_id") == null ? null : rs.getLong("checkout_id"),
                        rs.getString("operation_id"), rs.getString("detail"),
                        rs.getTimestamp("created_at").toInstant()),
                instanceId);
    }

    private static Template template(java.sql.ResultSet rs) throws java.sql.SQLException {
        return new Template(rs.getLong("id"), rs.getString("name"), rs.getLong("discount_cents"),
                rs.getInt("per_subject_limit"), rs.getInt("total_budget"), rs.getInt("claimed"),
                rs.getTimestamp("valid_from").toInstant(), rs.getTimestamp("valid_until").toInstant(),
                rs.getString("status"), rs.getBoolean("compensable"));
    }
}
