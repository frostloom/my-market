package com.frostloom.market.marketing;

import com.frostloom.market.analytics.AnalyticsFactOutbox;
import com.frostloom.market.analytics.CommerceFacts;
import com.frostloom.market.analytics.ConditionalUpdate;
import java.sql.PreparedStatement;
import java.sql.Statement;
import java.sql.Timestamp;
import java.time.Clock;
import java.time.Instant;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * JDBC persistence for the coupon ledger.
 *
 * <p>Every transition is a conditional update: the status the caller expects to
 * find is in the WHERE clause, so a release racing a redeem matches no row and
 * loses rather than overwriting the winner. The ledger row is appended in the
 * same transaction and its unique key makes a retried operation a no-op.
 *
 * <p>The claim is an insert into the instance table plus an increment of the
 * template's claimed count, both conditional: the count update refuses the
 * claim when the budget is gone even if Redis admitted it.
 */
public final class JdbcCouponStore implements CouponRepository, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;
    private final AnalyticsFactOutbox facts;
    private final Clock clock;

    public JdbcCouponStore(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcCouponStore(DataSource dataSource) {
        this(dataSource, AnalyticsFactOutbox.none(), Clock.systemUTC());
    }

    public JdbcCouponStore(DataSource dataSource, AnalyticsFactOutbox facts) {
        this(dataSource, facts, Clock.systemUTC());
    }

    public JdbcCouponStore(DataSource dataSource, AnalyticsFactOutbox facts, Clock clock) {
        this.jdbc = new JdbcTemplate(dataSource);
        PlatformTransactionManager manager = new DataSourceTransactionManager(dataSource);
        this.transaction = new TransactionTemplate(manager);
        this.facts = facts;
        this.clock = clock;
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
    public Optional<Long> findByClaimKey(String subjectId, long templateId, String idemKey) {
        List<Long> ids = jdbc.query(
                "SELECT id FROM coupon_instance WHERE subject_id = ? AND template_id = ?"
                        + " AND claim_key = ?",
                (rs, rowNum) -> rs.getLong("id"), subjectId, templateId, idemKey);
        return ids.stream().findFirst();
    }

    @Override
    public int countForSubject(String subjectId, long templateId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM coupon_instance WHERE subject_id = ? AND template_id = ?",
                Integer.class, subjectId, templateId);
        return count == null ? 0 : count;
    }

    /**
     * Claims an instance.
     *
     * <p>The template's budget is decremented first with a condition, so a claim
     * Redis admitted but the budget cannot cover is refused here. That update
     * also takes the template's row lock, which is what makes the per-subject
     * count below accurate: two concurrent claims by one subject serialise on
     * the template row, so the second sees the first's row and is refused.
     * Checking the count outside a lock would let both pass a read neither has
     * written yet. The instance insert follows in the same transaction; a
     * duplicate claim key rolls the budget back and returns the original.
     */
    @Override
    public long insert(String subjectId, long templateId, String idemKey) {
        return transaction.execute(status -> {
            int budget = jdbc.update(
                    "UPDATE coupon_template SET claimed = claimed + 1"
                            + " WHERE id = ? AND claimed < total_budget AND status = 'ACTIVE'",
                    templateId);
            if (budget == 0) {
                throw new IllegalStateException("template " + templateId + " has no budget left");
            }
            // Held under the template's row lock taken above. A claim key that
            // already exists is a replay and must converge, not be refused.
            Integer held = jdbc.queryForObject(
                    "SELECT COUNT(*) FROM coupon_instance WHERE subject_id = ? AND template_id = ?"
                            + " AND claim_key <> ?",
                    Integer.class, subjectId, templateId, idemKey);
            Integer limit = jdbc.queryForObject(
                    "SELECT per_subject_limit FROM coupon_template WHERE id = ?", Integer.class,
                    templateId);
            if (held != null && limit != null && held >= limit) {
                status.setRollbackOnly();
                throw new IllegalStateException(subjectId + " already holds " + held
                        + " of template " + templateId);
            }
            Timestamp expiresAt = jdbc.queryForObject(
                    "SELECT valid_until FROM coupon_template WHERE id = ?", Timestamp.class, templateId);
            KeyHolder keys = new GeneratedKeyHolder();
            try {
                jdbc.update(connection -> {
                    PreparedStatement statement = connection.prepareStatement(
                            "INSERT INTO coupon_instance"
                                    + " (template_id, subject_id, claim_key, status, expires_at, version)"
                                    + " VALUES (?, ?, ?, 'AVAILABLE', ?, 0)",
                            Statement.RETURN_GENERATED_KEYS);
                    statement.setLong(1, templateId);
                    statement.setString(2, subjectId);
                    statement.setString(3, idemKey);
                    statement.setTimestamp(4, expiresAt);
                    return statement;
                }, keys);
            } catch (DuplicateKeyException replay) {
                status.setRollbackOnly();
                return findByClaimKey(subjectId, templateId, idemKey)
                        .orElseThrow(() -> new IllegalStateException("duplicate claim with no row", replay));
            }
            long instanceId = keys.getKey().longValue();
            appendLedger(instanceId, "CLAIMED", null, idemKey, null);
            // The claim is durable once this transaction commits; a rolled-back
            // claim leaves no coupon and no fact. Platform-wide templates carry
            // the zero shop reference until templates are shop-scoped.
            facts.record(CommerceFacts.couponClaimed(instanceId, subjectId, templateId, 0L,
                    clock.instant()));
            return instanceId;
        });
    }

    @Override
    public Optional<Instance> find(long instanceId) {
        List<Instance> rows = jdbc.query(
                "SELECT id, subject_id, template_id, status, checkout_id FROM coupon_instance"
                        + " WHERE id = ?",
                (rs, rowNum) -> new Instance(rs.getLong("id"), rs.getString("subject_id"),
                        rs.getLong("template_id"), rs.getString("status"),
                        rs.getObject("checkout_id") == null ? null : rs.getLong("checkout_id")),
                instanceId);
        return rows.stream().findFirst();
    }

    /**
     * Locks a coupon for a checkout.
     *
     * <p>The status condition is the whole concurrency control: two checkouts
     * racing for one coupon both issue this update, and only the one whose
     * WHERE still matches AVAILABLE moves a row.
     */
    @Override
    public boolean lock(long instanceId, long checkoutId, String operationId) {
        return transaction.execute(status -> {
            int moved = jdbc.update(
                    "UPDATE coupon_instance SET status = 'LOCKED', checkout_id = ?,"
                            + " locked_at = CURRENT_TIMESTAMP, version = version + 1"
                            + " WHERE id = ? AND status = 'AVAILABLE'",
                    checkoutId, instanceId);
            if (moved == 0) {
                return false;
            }
            appendLedger(instanceId, "LOCKED", checkoutId, operationId, null);
            return true;
        });
    }

    @Override
    public boolean redeem(long instanceId, long checkoutId) {
        return ConditionalUpdate.record(transaction,
                () -> jdbc.update(
                        "UPDATE coupon_instance SET status = 'REDEEMED', redeemed_at = CURRENT_TIMESTAMP,"
                                + " version = version + 1"
                                + " WHERE id = ? AND status = 'LOCKED' AND checkout_id = ?",
                        instanceId, checkoutId),
                () -> {
                    appendLedger(instanceId, "REDEEMED", checkoutId,
                            "redeem:" + checkoutId, null);
                    Instance redeemed = find(instanceId)
                            .orElseThrow(() -> new IllegalStateException(
                                    "redeemed coupon " + instanceId + " disappeared"));
                    facts.record(CommerceFacts.couponRedeemed(instanceId, redeemed.subjectId(),
                            checkoutId, redeemed.templateId(), 0L, discountOf(instanceId),
                            clock.instant()));
                });
    }

    @Override
    public void release(long instanceId, long checkoutId, boolean expired) {
        ConditionalUpdate.record(transaction,
                () -> jdbc.update(
                        "UPDATE coupon_instance SET status = ?, checkout_id = NULL, version = version + 1"
                                + " WHERE id = ? AND status = 'LOCKED' AND checkout_id = ?",
                        expired ? "EXPIRED" : "AVAILABLE", instanceId, checkoutId),
                () -> {
                    appendLedger(instanceId, expired ? "EXPIRED" : "RELEASED", checkoutId,
                            "release:" + checkoutId, null);
                    Instance released = find(instanceId)
                            .orElseThrow(() -> new IllegalStateException(
                                    "released coupon " + instanceId + " disappeared"));
                    facts.record(CommerceFacts.couponReleased(instanceId, released.subjectId(),
                            checkoutId, released.templateId(), 0L,
                            expired ? "EXPIRED" : "AVAILABLE", clock.instant()));
                });
    }

    @Override
    public boolean compensationAllowed(long instanceId) {
        // The frozen rule lives with the template; this release's rule is that
        // a template marked compensable returns a replacement on a full refund.
        Integer allowed = jdbc.queryForObject(
                "SELECT t.compensable FROM coupon_template t JOIN coupon_instance i"
                        + " ON i.template_id = t.id WHERE i.id = ?",
                Integer.class, instanceId);
        return allowed != null && allowed == 1;
    }

    @Override
    public boolean claimCompensation(long refundId, long instanceId) {
        try {
            jdbc.update("INSERT INTO coupon_compensation (refund_id, instance_id, status)"
                    + " VALUES (?, ?, 'PENDING')", refundId, instanceId);
            return true;
        } catch (DuplicateKeyException replay) {
            return false;
        }
    }

    @Override
    public java.util.Optional<String> compensationStatus(long refundId, long instanceId) {
        List<String> rows = jdbc.query(
                "SELECT status FROM coupon_compensation WHERE refund_id = ? AND instance_id = ?",
                (rs, rowNum) -> rs.getString("status"), refundId, instanceId);
        return rows.stream().findFirst();
    }

    @Override
    public void markCompensationNotAllowed(long refundId, long instanceId) {
        jdbc.update("UPDATE coupon_compensation SET status = 'NOT_ALLOWED'"
                        + " WHERE refund_id = ? AND instance_id = ? AND status = 'PENDING'",
                refundId, instanceId);
    }

    @Override
    public java.util.Optional<Long> compensationReplacement(long refundId, long instanceId) {
        List<Long> rows = jdbc.query(
                "SELECT replacement_id FROM coupon_compensation"
                        + " WHERE refund_id = ? AND instance_id = ? AND status = 'ISSUED'"
                        + " AND replacement_id IS NOT NULL",
                (rs, rowNum) -> rs.getLong("replacement_id"), refundId, instanceId);
        return rows.stream().findFirst();
    }

    @Override
    public void markCompensationIssued(long refundId, long instanceId, long replacementId) {
        jdbc.update("UPDATE coupon_compensation SET status = 'ISSUED', replacement_id = ?"
                        + " WHERE refund_id = ? AND instance_id = ? AND status = 'PENDING'",
                replacementId, refundId, instanceId);
    }

    @Override
    public long issueReplacement(String subjectId, long templateId, String idemKey) {
        Optional<Long> replay = findByClaimKey(subjectId, templateId, idemKey);
        if (replay.isPresent()) {
            return replay.get();
        }
        return transaction.execute(status -> {
            KeyHolder keys = new GeneratedKeyHolder();
            jdbc.update(connection -> {
                PreparedStatement statement = connection.prepareStatement(
                        "INSERT INTO coupon_instance"
                                + " (template_id, subject_id, claim_key, status, expires_at, version)"
                                + " SELECT id, ?, ?, 'AVAILABLE', valid_until, 0 FROM coupon_template"
                                + " WHERE id = ?",
                        Statement.RETURN_GENERATED_KEYS);
                statement.setString(1, subjectId);
                statement.setString(2, idemKey);
                statement.setLong(3, templateId);
                return statement;
            }, keys);
            long instanceId = keys.getKey().longValue();
            appendLedger(instanceId, "COMPENSATED", null, idemKey, "replacement for a refund");
            return instanceId;
        });
    }

    @Override
    public int perSubjectLimit(long templateId) {
        Integer limit = jdbc.queryForObject(
                "SELECT per_subject_limit FROM coupon_template WHERE id = ?", Integer.class, templateId);
        return limit == null ? 1 : limit;
    }

    /**
     * The coupon's discount, read from its template in one statement.
     *
     * <p>The instance carries no amount of its own, so this joins the template
     * the instance was issued under. A missing row is a programming error — the
     * caller only quotes a coupon it has already found — so it throws rather
     * than returning zero, which would be a silent free coupon.
     */
    @Override
    public long discountOf(long instanceId) {
        Long cents = jdbc.queryForObject(
                "SELECT t.discount_cents FROM coupon_template t JOIN coupon_instance i"
                        + " ON i.template_id = t.id WHERE i.id = ?",
                Long.class, instanceId);
        if (cents == null) {
            throw new IllegalStateException("coupon " + instanceId + " has no template");
        }
        return cents;
    }

    @Override
    public boolean isExpired(long instanceId, Instant now) {
        Boolean expired = jdbc.queryForObject(
                "SELECT expires_at <= ? FROM coupon_instance WHERE id = ?",
                Boolean.class, Timestamp.from(now), instanceId);
        return Boolean.TRUE.equals(expired);
    }

    @Override
    public List<Long> lockedFor(long checkoutId, String operationId) {
        return jdbc.query(
                "SELECT id FROM coupon_instance WHERE checkout_id = ? AND status = 'LOCKED'",
                (rs, rowNum) -> rs.getLong("id"), checkoutId);
    }

    private void appendLedger(long instanceId, String event, Long checkoutId, String operationId,
            String detail) {
        try {
            jdbc.update("INSERT INTO coupon_ledger (instance_id, event, checkout_id, operation_id, detail)"
                            + " VALUES (?, ?, ?, ?, ?)",
                    instanceId, event, checkoutId, operationId, detail);
        } catch (DuplicateKeyException alreadyRecorded) {
            // The movement was recorded by an earlier attempt of this operation;
            // the unique key is what makes the retry a no-op.
        }
    }

    /** Seeds a template; returns its id. */
    public long insertTemplate(String name, long discountCents, int perSubjectLimit, int totalBudget,
            Instant validFrom, Instant validUntil, boolean compensable) {
        KeyHolder keys = new GeneratedKeyHolder();
        jdbc.update(connection -> {
            PreparedStatement statement = connection.prepareStatement(
                    "INSERT INTO coupon_template"
                            + " (name, discount_cents, per_subject_limit, total_budget, claimed,"
                            + " valid_from, valid_until, status, compensable)"
                            + " VALUES (?, ?, ?, ?, 0, ?, ?, 'ACTIVE', ?)",
                    Statement.RETURN_GENERATED_KEYS);
            statement.setString(1, name);
            statement.setLong(2, discountCents);
            statement.setInt(3, perSubjectLimit);
            statement.setInt(4, totalBudget);
            statement.setTimestamp(5, Timestamp.from(validFrom));
            statement.setTimestamp(6, Timestamp.from(validUntil));
            statement.setBoolean(7, compensable);
            return statement;
        }, keys);
        return keys.getKey().longValue();
    }

    /** Test hook: the template's claimed count. */
    public int claimed(long templateId) {
        return jdbc.queryForObject("SELECT claimed FROM coupon_template WHERE id = ?",
                Integer.class, templateId);
    }

    /** Test hook: the ledger movements for an instance. */
    public List<String> ledger(long instanceId) {
        return jdbc.query("SELECT event FROM coupon_ledger WHERE instance_id = ? ORDER BY id",
                (rs, rowNum) -> rs.getString("event"), instanceId);
    }
}
