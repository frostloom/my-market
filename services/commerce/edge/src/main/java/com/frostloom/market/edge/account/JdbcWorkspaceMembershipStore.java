package com.frostloom.market.edge.account;

import java.util.List;
import java.util.OptionalLong;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * The authority for which AI workspace a subject's grants go to.
 *
 * <p>The row is read by Trade (under its cross-authority read grant) to resolve
 * a buyer's beneficiary workspace, and written only here, by the edge process
 * that owns the account. A workspace id is never accepted from a request body:
 * the verified subject is what the lookup is keyed on.
 *
 * <p>The default is written with the row it belongs to in one transaction: a
 * subject may hold a personal and several organisation workspaces, and a grant
 * must name exactly one. Setting a new default clears the old one first, so the
 * lookup can never see two candidates.
 */
public final class JdbcWorkspaceMembershipStore implements AutoCloseable {

    private static final List<String> KINDS = List.of("PERSONAL", "ORGANIZATION");

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;

    public JdbcWorkspaceMembershipStore(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcWorkspaceMembershipStore(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
        PlatformTransactionManager manager = new DataSourceTransactionManager(dataSource);
        this.transaction = new TransactionTemplate(manager);
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    /**
     * The workspace a grant for {@code subjectId} is made against.
     *
     * <p>Empty when the subject has no workspace: a plain customer buying
     * physical goods needs none, and a guessed id would credit whichever tenant
     * it happened to name.
     */
    public OptionalLong defaultWorkspaceFor(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            return OptionalLong.empty();
        }
        List<Long> rows = jdbc.query(
                "SELECT workspace_id FROM ai_workspace_membership"
                        + " WHERE subject_id = ? AND is_default = TRUE",
                (rs, rowNum) -> rs.getLong("workspace_id"), subjectId);
        return rows.stream().findFirst().map(OptionalLong::of).orElse(OptionalLong.empty());
    }

    /**
     * Adds a membership, making it the subject's default when asked.
     *
     * <p>Refuses an unknown kind before touching the database, and refuses a
     * second default for the same subject: the two candidates would make which
     * tenant a grant credits depend on row order.
     */
    public void add(String subjectId, long workspaceId, String kind, boolean isDefault) {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
        if (!KINDS.contains(kind)) {
            throw new IllegalArgumentException("workspaceKind must be PERSONAL or ORGANIZATION");
        }
        transaction.executeWithoutResult(status -> {
            if (isDefault) {
                OptionalLong existing = defaultWorkspaceFor(subjectId);
                if (existing.isPresent() && existing.getAsLong() != workspaceId) {
                    throw new IllegalStateException(subjectId + " already has a default workspace");
                }
                jdbc.update("UPDATE ai_workspace_membership SET is_default = FALSE"
                        + " WHERE subject_id = ?", subjectId);
            }
            jdbc.update("INSERT INTO ai_workspace_membership"
                            + " (subject_id, workspace_id, workspace_kind, is_default)"
                            + " VALUES (?, ?, ?, ?)",
                    subjectId, workspaceId, kind, isDefault);
        });
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own.
    }
}
