package com.frostloom.market.review;

import com.frostloom.market.analytics.AnalyticsFactOutbox;
import com.frostloom.market.analytics.CommerceFacts;
import com.frostloom.market.analytics.ConditionalUpdate;
import com.frostloom.market.media.MediaReferences;
import java.sql.PreparedStatement;
import java.sql.Statement;
import java.time.Clock;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * JDBC persistence for reviews.
 *
 * <p>Every transition is a conditional update: the status the caller expects
 * and the version it read are in the WHERE clause, so a stale moderator
 * matches no row and loses instead of overwriting a newer state. A zero-row
 * update is reported as a lost race, never as success.
 */
public final class JdbcReviewStore implements ReviewRepository, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;
    private final AnalyticsFactOutbox facts;
    private final Clock clock;

    public JdbcReviewStore(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcReviewStore(DataSource dataSource) {
        this(dataSource, AnalyticsFactOutbox.none(), Clock.systemUTC());
    }

    public JdbcReviewStore(DataSource dataSource, AnalyticsFactOutbox facts) {
        this(dataSource, facts, Clock.systemUTC());
    }

    public JdbcReviewStore(DataSource dataSource, AnalyticsFactOutbox facts, Clock clock) {
        this.jdbc = new JdbcTemplate(dataSource);
        PlatformTransactionManager manager = new DataSourceTransactionManager(dataSource);
        this.transaction = new TransactionTemplate(manager);
        this.facts = facts;
        this.clock = clock;
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own.
    }

    @Override
    public Optional<Long> findByCommandKey(String subjectId, long orderId, long lineId,
            String idemKey) {
        List<Long> ids = jdbc.query(
                "SELECT id FROM review WHERE subject_id = ? AND order_id = ? AND line_id = ?"
                        + " AND command_key = ?",
                (rs, rowNum) -> rs.getLong("id"), subjectId, orderId, lineId, idemKey);
        return ids.stream().findFirst();
    }

    @Override
    public boolean existsForLine(long orderId, long lineId, String subjectId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM review WHERE order_id = ? AND line_id = ? AND subject_id = ?",
                Integer.class, orderId, lineId, subjectId);
        return count != null && count > 0;
    }

    /**
     * Inserts a review.
     *
     * <p>The unique key on the line is the one-review-per-line rule; the unique
     * key on the command is the replay deduplicator. A duplicate is a replay,
     * so it returns the stored id rather than failing the caller's retry.
     */
    @Override
    public long insert(Review review) {
        return insertWithFact(review, null);
    }

    @Override
    public long insert(Review review, ReviewEligibility eligibility) {
        return insertWithFact(review, eligibility);
    }

    private long insertWithFact(Review review, ReviewEligibility eligibility) {
        try {
            Long inserted = transaction.execute(status -> {
                KeyHolder keys = new GeneratedKeyHolder();
                jdbc.update(connection -> {
                    PreparedStatement statement = connection.prepareStatement(
                            "INSERT INTO review (subject_id, order_id, line_id, shop_id, rating, text,"
                                    + " verified_purchase, status, merchant_reply, command_key,"
                                    + " images_json, version)"
                                    + " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                            Statement.RETURN_GENERATED_KEYS);
                    statement.setString(1, review.subjectId());
                    statement.setLong(2, review.orderId());
                    statement.setLong(3, review.lineId());
                    statement.setLong(4, review.shopId());
                    statement.setInt(5, review.rating());
                    statement.setString(6, review.text());
                    statement.setBoolean(7, review.verifiedPurchase());
                    statement.setString(8, review.status());
                    statement.setString(9, review.merchantReply());
                    statement.setString(10, review.commandKey());
                    statement.setString(11, MediaReferences.encode(review.images()));
                    statement.setLong(12, review.version());
                    return statement;
                }, keys);
                long id = keys.getKey().longValue();
                if (eligibility != null && eligibility.productId() > 0) {
                    jdbc.update("INSERT INTO review_product (review_id, product_id) VALUES (?, ?)",
                            id, eligibility.productId());
                }
                if (eligibility != null) {
                    long merchantOrderId = eligibility.merchantOrderId() > 0
                            ? eligibility.merchantOrderId() : review.orderId();
                    long productId = eligibility.productId() > 0
                            ? eligibility.productId() : review.lineId();
                    String reference = eligibility.reference() == null
                            || eligibility.reference().isBlank()
                            ? "delivered-line:" + review.orderId() + ":" + review.lineId()
                            : eligibility.reference();
                    facts.record(CommerceFacts.reviewSubmitted(id, merchantOrderId,
                            eligibility.lineNo(), review.subjectId(), review.shopId(), productId,
                            reference, clock.instant()));
                }
                return id;
            });
            return inserted == null ? 0L : inserted;
        } catch (DuplicateKeyException replay) {
            return findByCommandKey(review.subjectId(), review.orderId(), review.lineId(),
                    review.commandKey())
                    .orElseThrow(() -> new IllegalStateException(
                            "a duplicate review with no original row", replay));
        }
    }

    @Override
    public Optional<Review> find(long reviewId) {
        List<Review> rows = jdbc.query(
                "SELECT id, subject_id, order_id, line_id, shop_id, rating, text,"
                        + " verified_purchase, status, merchant_reply, version, command_key,"
                        + " images_json, created_at"
                        + " FROM review WHERE id = ?",
                (rs, rowNum) -> map(rs), reviewId);
        return rows.stream().findFirst();
    }

    @Override
    public Optional<Review> findByLine(long orderId, long lineId) {
        List<Review> rows = jdbc.query(
                "SELECT id, subject_id, order_id, line_id, shop_id, rating, text,"
                        + " verified_purchase, status, merchant_reply, version, command_key,"
                        + " images_json, created_at"
                        + " FROM review WHERE order_id = ? AND line_id = ?",
                (rs, rowNum) -> map(rs), orderId, lineId);
        return rows.stream().findFirst();
    }

    @Override
    public List<Review> findBySubject(String subjectId) {
        return jdbc.query(
                "SELECT id, subject_id, order_id, line_id, shop_id, rating, text,"
                        + " verified_purchase, status, merchant_reply, version, command_key,"
                        + " images_json, created_at"
                        + " FROM review WHERE subject_id = ? ORDER BY id DESC",
                (rs, rowNum) -> map(rs), subjectId);
    }

    @Override
    public List<Review> findPublishedForShop(long shopId) {
        return jdbc.query(
                "SELECT id, subject_id, order_id, line_id, shop_id, rating, text,"
                        + " verified_purchase, status, merchant_reply, version, command_key,"
                        + " images_json, created_at"
                        + " FROM review WHERE shop_id = ? AND status = 'PUBLISHED' ORDER BY id DESC",
                (rs, rowNum) -> map(rs), shopId);
    }

    @Override
    public List<Review> findPublishedForProduct(long productId) {
        return jdbc.query(
                "SELECT r.id, r.subject_id, r.order_id, r.line_id, r.shop_id, r.rating, r.text,"
                        + " r.verified_purchase, r.status, r.merchant_reply, r.version,"
                        + " r.command_key, r.images_json, r.created_at"
                        + " FROM review r JOIN review_product rp ON rp.review_id = r.id"
                        + " WHERE rp.product_id = ? AND r.status = 'PUBLISHED' ORDER BY r.id DESC",
                (rs, rowNum) -> map(rs), productId);
    }

    @Override
    public Optional<Review> findProductReviewBySubject(long productId, String subjectId) {
        return jdbc.query(
                "SELECT r.id, r.subject_id, r.order_id, r.line_id, r.shop_id, r.rating, r.text,"
                        + " r.verified_purchase, r.status, r.merchant_reply, r.version,"
                        + " r.command_key, r.images_json, r.created_at"
                        + " FROM review r JOIN review_product rp ON rp.review_id = r.id"
                        + " WHERE rp.product_id = ? AND r.subject_id = ? ORDER BY r.id DESC LIMIT 1",
                (rs, rowNum) -> map(rs), productId, subjectId).stream().findFirst();
    }

    @Override
    public List<Review> findAllForShop(long shopId) {
        return jdbc.query(
                "SELECT id, subject_id, order_id, line_id, shop_id, rating, text,"
                        + " verified_purchase, status, merchant_reply, version, command_key,"
                        + " images_json, created_at"
                        + " FROM review WHERE shop_id = ? ORDER BY id DESC",
                (rs, rowNum) -> map(rs), shopId);
    }

    @Override
    public List<Review> findPendingModeration() {
        return jdbc.query(
                "SELECT id, subject_id, order_id, line_id, shop_id, rating, text,"
                        + " verified_purchase, status, merchant_reply, version, command_key,"
                        + " images_json, created_at"
                        + " FROM review WHERE status = 'PENDING_MODERATION' ORDER BY id DESC",
                (rs, rowNum) -> map(rs));
    }

    @Override
    public boolean moveStatus(long reviewId, String from, String to, long expectedVersion) {
        return ConditionalUpdate.record(transaction,
                () -> jdbc.update(
                        "UPDATE review SET status = ?, version = version + 1"
                                + " WHERE id = ? AND status = ? AND version = ?",
                        to, reviewId, from, expectedVersion),
                () -> {
                    Review changed = find(reviewId).orElseThrow(() -> new IllegalStateException(
                            "moderated review " + reviewId + " disappeared"));
                    String decisionId = "review:" + reviewId + ":status:" + changed.version();
                    facts.record(CommerceFacts.reviewModerated(reviewId, decisionId,
                            changed.status(), changed.version(), clock.instant()));
                });
    }

    @Override
    public boolean setVerified(long reviewId, boolean verified) {
        return jdbc.update(
                "UPDATE review SET verified_purchase = ? WHERE id = ?", verified, reviewId) > 0;
    }

    @Override
    public boolean saveReply(long reviewId, String reply, long expectedVersion) {
        return jdbc.update(
                "UPDATE review SET merchant_reply = ?, version = version + 1"
                        + " WHERE id = ? AND status = 'PUBLISHED' AND version = ?",
                reply, reviewId, expectedVersion) > 0;
    }

    private static Review map(java.sql.ResultSet rs) throws java.sql.SQLException {
        java.sql.Timestamp created = rs.getTimestamp("created_at");
        return new Review(rs.getLong("id"), rs.getString("subject_id"), rs.getLong("order_id"),
                rs.getLong("line_id"), rs.getLong("shop_id"), rs.getInt("rating"),
                rs.getString("text"), rs.getBoolean("verified_purchase"), rs.getString("status"),
                rs.getString("merchant_reply"), rs.getLong("version"),
                rs.getString("command_key"),
                created == null ? null : created.toInstant().toString(),
                MediaReferences.decode(rs.getString("images_json")));
    }

    private static DataSource dataSource(String url, String username, String password) {
        org.springframework.jdbc.datasource.DriverManagerDataSource source =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }
}
