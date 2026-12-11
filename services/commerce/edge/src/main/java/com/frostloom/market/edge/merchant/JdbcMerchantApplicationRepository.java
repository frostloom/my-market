package com.frostloom.market.edge.merchant;

import com.frostloom.market.merchant.ApplicationStatus;
import com.frostloom.market.merchant.ApprovedMerchant;
import com.frostloom.market.merchant.MerchantApplication;
import com.frostloom.market.merchant.MerchantApplicationRepository;
import java.sql.PreparedStatement;
import java.sql.Statement;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * JDBC persistence for onboarding applications.
 *
 * <p>Plain {@link JdbcTemplate}, not a mapper: the module has no MyBatis starter
 * yet, and a hand-written statement here is small enough that the SQL is the
 * documentation. The version check is the SQL's own — {@code approve} updates
 * only while the row is still PENDING at the version the reviewer read, so a
 * stale reviewer matches zero rows.
 *
 * <p>Approval is one transaction over four tables. The status flip, the
 * merchant, the shop and the owner's membership are one fact: an application
 * marked APPROVED whose shop did not commit would leave the applicant holding
 * an id no product command recognises, because drafting checks
 * {@code shop_membership}. If any insert fails, the conditional update is
 * rolled back with it and the application stays pending — the reviewer retries.
 */
public final class JdbcMerchantApplicationRepository implements MerchantApplicationRepository {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;

    public JdbcMerchantApplicationRepository(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.transaction = new TransactionTemplate(new DataSourceTransactionManager(dataSource));
    }

    /** A store of its own, for a test or a one-off tool with no Spring context. */
    public JdbcMerchantApplicationRepository(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    private static DataSource dataSource(String url, String username, String password) {
        org.springframework.jdbc.datasource.DriverManagerDataSource source =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    /** Closes nothing: JdbcTemplate holds no connection of its own. */
    public void close() {
    }

    @Override
    public Optional<MerchantApplication> findPendingForSubject(String subjectId) {
        List<MerchantApplication> rows = jdbc.query(
                "SELECT id, subject_id, shop_name, contact_phone, status, version"
                        + " FROM merchant_application WHERE subject_id = ? AND status = 'PENDING'",
                (rs, rowNum) -> row(rs), subjectId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<MerchantApplication> findById(long id) {
        List<MerchantApplication> rows = jdbc.query(
                "SELECT id, subject_id, shop_name, contact_phone, status, version"
                        + " FROM merchant_application WHERE id = ?",
                (rs, rowNum) -> row(rs), id);
        return rows.stream().findFirst();
    }

    /**
     * The subject's newest application, whatever its status.
     *
     * <p>Ordered by id descending rather than by {@code created_at}: the id is
     * the insertion order and two rows created in the same second tie on the
     * timestamp, which would make "which one is current" a coin flip.
     */
    @Override
    public Optional<MerchantApplication> findLatestForSubject(String subjectId) {
        List<MerchantApplication> rows = jdbc.query(
                "SELECT id, subject_id, shop_name, contact_phone, status, version"
                        + " FROM merchant_application WHERE subject_id = ? ORDER BY id DESC LIMIT 1",
                (rs, rowNum) -> row(rs), subjectId);
        return rows.stream().findFirst();
    }

    @Override
    public List<MerchantApplication> findAllPending() {
        return jdbc.query(
                "SELECT id, subject_id, shop_name, contact_phone, status, version"
                        + " FROM merchant_application WHERE status = 'PENDING' ORDER BY id",
                (rs, rowNum) -> row(rs));
    }

    private static MerchantApplication row(java.sql.ResultSet rs) throws java.sql.SQLException {
        return new MerchantApplication(rs.getLong("id"), rs.getString("subject_id"),
                rs.getString("shop_name"), rs.getString("contact_phone"),
                ApplicationStatus.valueOf(rs.getString("status")), rs.getLong("version"));
    }

    /**
     * Flips the status and mints the merchant, the shop and the owner's
     * membership, in one transaction.
     *
     * <p>The first statement is the gate: it updates only a row that is still
     * PENDING at the expected version, so whichever reviewer commits first wins
     * and the other matches zero rows. Nothing is written after a zero-row
     * update — the conditional statement is the whole concurrency story.
     */
    @Override
    public Optional<ApprovedMerchant> approve(long applicationId, long expectedVersion) {
        return transaction.execute(status -> {
            int moved = jdbc.update(
                    "UPDATE merchant_application SET status = 'APPROVED', version = version + 1"
                            + " WHERE id = ? AND version = ? AND status = 'PENDING'",
                    applicationId, expectedVersion);
            if (moved == 0) {
                return Optional.<ApprovedMerchant>empty();
            }
            MerchantApplication application = findById(applicationId)
                    .orElseThrow(() -> new IllegalStateException(
                            "application " + applicationId + " vanished mid-approval"));
            long merchantId = insertReturningId(
                    "INSERT INTO merchant (subject_id, name, status, version)"
                            + " VALUES (?, ?, 'ACTIVE', 1)",
                    application.subjectId(), application.shopName());
            long shopId = insertReturningId(
                    "INSERT INTO shop (merchant_id, name, status, version)"
                            + " VALUES (?, ?, 'ACTIVE', 1)",
                    merchantId, application.shopName());
            // The owner's membership is what makes the merchant's next command
            // allowed; without it the shop id is a number nothing recognises.
            jdbc.update("INSERT INTO shop_membership (subject_id, shop_id, role)"
                    + " VALUES (?, ?, 'OWNER')", application.subjectId(), shopId);
            return Optional.of(new ApprovedMerchant(merchantId, shopId));
        });
    }

    /**
     * Flips a pending application to REJECTED.
     *
     * <p>The same conditional statement as approval's first line, minus the
     * mint: a stale reviewer or an already-decided row matches nothing. The
     * row stays — it is the record of what was decided and why the subject's
     * pending slot is free again.
     */
    @Override
    public boolean reject(long applicationId, long expectedVersion) {
        return jdbc.update(
                "UPDATE merchant_application SET status = 'REJECTED', version = version + 1"
                        + " WHERE id = ? AND version = ? AND status = 'PENDING'",
                applicationId, expectedVersion) == 1;
    }

    private long insertReturningId(String sql, Object... arguments) {        KeyHolder keys = new GeneratedKeyHolder();
        jdbc.update(connection -> {
            PreparedStatement statement = connection.prepareStatement(sql,
                    Statement.RETURN_GENERATED_KEYS);
            for (int i = 0; i < arguments.length; i++) {
                statement.setObject(i + 1, arguments[i]);
            }
            return statement;
        }, keys);
        return keys.getKey().longValue();
    }

    @Override
    public MerchantApplication save(MerchantApplication application) {
        if (application.id() == 0) {
            KeyHolder keys = new GeneratedKeyHolder();
            jdbc.update(connection -> {
                var statement = connection.prepareStatement(
                        "INSERT INTO merchant_application"
                                + " (subject_id, shop_name, contact_phone, status, version)"
                                + " VALUES (?, ?, ?, ?, ?)",
                        new String[] {"id"});
                statement.setString(1, application.subjectId());
                statement.setString(2, application.shopName());
                statement.setString(3, application.contactPhone());
                statement.setString(4, application.status().name());
                statement.setLong(5, application.version());
                return statement;
            }, keys);
            return new MerchantApplication(
                    keys.getKey().longValue(), application.subjectId(), application.shopName(),
                    application.contactPhone(), application.status(), application.version());
        }
        jdbc.update("UPDATE merchant_application SET status = ?, version = ? WHERE id = ?",
                application.status().name(), application.version(), application.id());
        return application;
    }

    @Override
    public int countApplicationsFor(String subjectId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM merchant_application WHERE subject_id = ?", Integer.class, subjectId);
        return count == null ? 0 : count;
    }

    @Override
    public int countApproved() {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM merchant_application WHERE status = 'APPROVED'", Integer.class);
        return count == null ? 0 : count;
    }
}
