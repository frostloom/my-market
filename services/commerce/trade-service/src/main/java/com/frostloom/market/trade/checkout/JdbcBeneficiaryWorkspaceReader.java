package com.frostloom.market.trade.checkout;

import com.frostloom.market.account.BillingWorkspaceClient;
import com.frostloom.market.account.BillingWorkspaceClient.WorkspaceGrant;
import java.util.List;
import java.util.OptionalLong;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * The buyer's beneficiary workspace.
 *
 * <p>Commerce Core's {@code ai_workspace_membership} supplies the buyer's
 * default mapping; Trade holds a read-only grant on it and never writes the
 * table. Before a workspace is used for an entitlement, Billing's access API
 * confirms that the verified subject is still an active OWNER of that
 * workspace. An explicit selection goes straight to Billing's check; the
 * mapping only chooses the default when the request names none.
 */
public final class JdbcBeneficiaryWorkspaceReader implements BeneficiaryWorkspacePort {

    private final JdbcTemplate jdbc;
    private final BillingWorkspaceClient billing;

    public JdbcBeneficiaryWorkspaceReader(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcBeneficiaryWorkspaceReader(String url, String username, String password,
            BillingWorkspaceClient billing) {
        this(dataSource(url, username, password), billing);
    }

    public JdbcBeneficiaryWorkspaceReader(DataSource dataSource) {
        this(dataSource, new BillingWorkspaceClient("", ""));
    }

    public JdbcBeneficiaryWorkspaceReader(DataSource dataSource, BillingWorkspaceClient billing) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.billing = billing;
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

    @Override
    public boolean canReceivePurchase(String subjectId, long workspaceId) {
        if (subjectId == null || subjectId.isBlank() || workspaceId <= 0) {
            return false;
        }
        return billing.findAccess(subjectId, workspaceId)
                .filter(WorkspaceGrant::isOwner)
                .isPresent();
    }
}
