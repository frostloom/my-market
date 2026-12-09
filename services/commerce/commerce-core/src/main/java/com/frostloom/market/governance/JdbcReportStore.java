package com.frostloom.market.governance;

import java.sql.PreparedStatement;
import java.sql.Statement;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;

/**
 * JDBC persistence for reports and the audit trail.
 *
 * <p>The evidence reference is written once, at insert, and never updated: a
 * later edit to the reported content cannot change what the adjudicator sees.
 * Status moves are conditional on the state the caller read, so a late command
 * matches no row instead of skipping a step.
 */
public final class JdbcReportStore implements ReportRepository, AuditTrail, AutoCloseable {

    private final JdbcTemplate jdbc;

    public JdbcReportStore(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcReportStore(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own.
    }

    @Override
    public Optional<Long> findByCommandKey(String reporter, String targetType, long targetId,
            String reason, String idemKey) {
        List<Long> ids = jdbc.query(
                "SELECT id FROM governance_report WHERE reporter_subject_id = ? AND target_type = ?"
                        + " AND target_id = ? AND reason = ? AND command_key = ?",
                (rs, rowNum) -> rs.getLong("id"), reporter, targetType, targetId, reason, idemKey);
        return ids.stream().findFirst();
    }

    @Override
    public boolean existsOpenFor(String reporter, String targetType, long targetId,
            String reason) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM governance_report WHERE reporter_subject_id = ?"
                        + " AND target_type = ? AND target_id = ? AND reason = ?"
                        + " AND status <> 'closed'",
                Integer.class, reporter, targetType, targetId, reason);
        return count != null && count > 0;
    }

    @Override
    public long insert(Report report) {
        KeyHolder keys = new GeneratedKeyHolder();
        try {
            jdbc.update(connection -> {
                PreparedStatement statement = connection.prepareStatement(
                        "INSERT INTO governance_report (reporter_subject_id, target_type, target_id,"
                                + " shop_id, reason, evidence_ref, status, command_key)"
                                + " VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
                        Statement.RETURN_GENERATED_KEYS);
                statement.setString(1, report.reporterSubjectId());
                statement.setString(2, report.targetType());
                statement.setLong(3, report.targetId());
                statement.setLong(4, report.shopId());
                statement.setString(5, report.reason());
                statement.setString(6, report.evidenceRef());
                statement.setString(7, report.status());
                statement.setString(8, report.commandKey());
                return statement;
            }, keys);
        } catch (DuplicateKeyException replay) {
            return findByCommandKey(report.reporterSubjectId(), report.targetType(),
                    report.targetId(), report.reason(), report.commandKey())
                    .orElseThrow(() -> new IllegalStateException(
                            "a duplicate report with no original row", replay));
        }
        return keys.getKey().longValue();
    }

    @Override
    public Optional<Report> find(long reportId) {
        List<Report> rows = jdbc.query(
                "SELECT id, reporter_subject_id, target_type, target_id, shop_id, reason,"
                        + " evidence_ref, status, command_key FROM governance_report WHERE id = ?",
                (rs, rowNum) -> map(rs),
                reportId);
        return rows.stream().findFirst();
    }

    @Override
    public List<Report> findByReporter(String reporterSubjectId) {
        return jdbc.query(
                "SELECT id, reporter_subject_id, target_type, target_id, shop_id, reason,"
                        + " evidence_ref, status, command_key FROM governance_report"
                        + " WHERE reporter_subject_id = ? ORDER BY id DESC",
                (rs, rowNum) -> map(rs), reporterSubjectId);
    }

    @Override
    public List<Report> findOpen() {
        return jdbc.query(
                "SELECT id, reporter_subject_id, target_type, target_id, shop_id, reason,"
                        + " evidence_ref, status, command_key FROM governance_report"
                        + " WHERE status <> 'closed' ORDER BY id DESC",
                (rs, rowNum) -> map(rs));
    }

    @Override
    public boolean move(long reportId, String from, String to) {
        return jdbc.update(
                "UPDATE governance_report SET status = ? WHERE id = ? AND status = ?",
                to, reportId, from) > 0;
    }

    private static Report map(java.sql.ResultSet rs) throws java.sql.SQLException {
        return new Report(rs.getLong("id"), rs.getString("reporter_subject_id"),
                rs.getString("target_type"), rs.getLong("target_id"),
                rs.getLong("shop_id"), rs.getString("reason"),
                rs.getString("evidence_ref"), rs.getString("status"),
                rs.getString("command_key"));
    }

    // ---- audit ----

    @Override
    public void record(AuditTrail.Entry entry) {
        jdbc.update("INSERT INTO governance_audit"
                        + " (actor_subject_id, object_type, object_id, action, detail)"
                        + " VALUES (?, ?, ?, ?, ?)",
                entry.actorSubjectId(), entry.objectType(), entry.objectId(), entry.action(),
                entry.detail());
    }

    @Override
    public List<AuditTrail.Entry> entriesFor(String objectType, long objectId) {
        return jdbc.query(
                "SELECT actor_subject_id, object_type, object_id, action, detail"
                        + " FROM governance_audit WHERE object_type = ? AND object_id = ?"
                        + " ORDER BY id",
                (rs, rowNum) -> new AuditTrail.Entry(rs.getString("actor_subject_id"),
                        rs.getString("object_type"), rs.getLong("object_id"),
                        rs.getString("action"), rs.getString("detail")),
                objectType, objectId);
    }

    private static DataSource dataSource(String url, String username, String password) {
        org.springframework.jdbc.datasource.DriverManagerDataSource source =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }
}
