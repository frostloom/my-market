package com.frostloom.market.trade.checkout;

import java.util.List;
import java.util.OptionalLong;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * The buyer's beneficiary workspace, read from Commerce Core's authority.
 *
 * <p>Trade holds a read-only grant on {@code ai_workspace_membership}: it reads
 * the buyer's default workspace and never writes the table. The lookup is keyed
 * on the verified subject — never a workspace id from a request body — and an
 * empty answer is a real answer: a plain customer buying physical goods has no
 * workspace, and an AI line with none is refused rather than credited to a
 * guessed tenant.
 */
public final class JdbcBeneficiaryWorkspaceReader implements BeneficiaryWorkspacePort {

    private final JdbcTemplate jdbc;

    public JdbcBeneficiaryWorkspaceReader(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcBeneficiaryWorkspaceReader(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    private static DataSource dataSource(String url, String username, String password) {
        org.springframework.jdbc.datasource.DriverManagerDataSource source =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    @Override
    public OptionalLong workspaceFor(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            return OptionalLong.empty();
        }
        List<Long> rows = jdbc.query(
                "SELECT workspace_id FROM ai_workspace_membership"
                        + " WHERE subject_id = ? AND is_default = TRUE",
                (rs, rowNum) -> rs.getLong("workspace_id"), subjectId);
        return rows.stream().findFirst().map(OptionalLong::of).orElse(OptionalLong.empty());
    }
}
