package com.frostloom.market.edge.merchant;

import com.frostloom.market.merchant.ApplicationStatus;
import com.frostloom.market.merchant.MerchantApplication;
import com.frostloom.market.merchant.MerchantApplicationRepository;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;

/**
 * JDBC persistence for onboarding applications.
 *
 * <p>Plain {@link JdbcTemplate}, not a mapper: the module has no MyBatis starter
 * yet, and a hand-written statement here is small enough that the SQL is the
 * documentation. The version check is the SQL's own — {@code approve} updates
 * only while the row is still at the version the reviewer read, so a stale
 * reviewer matches zero rows and the service reports an optimistic lock.
 */
public final class JdbcMerchantApplicationRepository implements MerchantApplicationRepository {

    private final JdbcTemplate jdbc;

    public JdbcMerchantApplicationRepository(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public Optional<MerchantApplication> findPendingForSubject(String subjectId) {
        List<MerchantApplication> rows = jdbc.query(
                "SELECT id, subject_id, shop_name, contact_phone, status, version"
                        + " FROM merchant_application WHERE subject_id = ? AND status = 'PENDING'",
                (rs, rowNum) -> new MerchantApplication(
                        rs.getLong("id"), rs.getString("subject_id"), rs.getString("shop_name"),
                        rs.getString("contact_phone"), ApplicationStatus.valueOf(rs.getString("status")),
                        rs.getLong("version")),
                subjectId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<MerchantApplication> findById(long id) {
        List<MerchantApplication> rows = jdbc.query(
                "SELECT id, subject_id, shop_name, contact_phone, status, version"
                        + " FROM merchant_application WHERE id = ?",
                (rs, rowNum) -> new MerchantApplication(
                        rs.getLong("id"), rs.getString("subject_id"), rs.getString("shop_name"),
                        rs.getString("contact_phone"), ApplicationStatus.valueOf(rs.getString("status")),
                        rs.getLong("version")),
                id);
        return rows.stream().findFirst();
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
