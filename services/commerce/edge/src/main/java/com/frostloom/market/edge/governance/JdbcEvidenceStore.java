package com.frostloom.market.edge.governance;

import com.frostloom.market.governance.EvidenceStore;
import com.frostloom.market.governance.EvidenceStore.EvidenceContent;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * Captures the content a report is about.
 *
 * <p>The reference is taken at submit, against the version the reporter says
 * they saw, and never recomputed. That is the point: an edit after the report
 * must not change what the adjudicator is judging. So this store refuses a
 * version that is not the current one rather than quietly reading the live row
 * — a report naming v2 of a review that is now v3 is a report about v2, and the
 * adjudicator needs to see what was reported, not what is there now.
 *
 * <p>A review's content version is its {@code version} column: every
 * moderation or reply moves it. A message has no version — the body is
 * immutable once sent — so its version is always 1 and its reference is the
 * message's own sequence, which cannot change either.
 *
 * <p>The reference is a string the adjudicator can read: the row it names, at
 * the version it names. A hash would be more compact and prove nothing here,
 * because the row is still there to read.
 */
public final class JdbcEvidenceStore implements EvidenceStore {

    private final JdbcTemplate jdbc;

    public JdbcEvidenceStore(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public String snapshot(String targetType, long targetId, long contentVersion) {
        return switch (targetType == null ? "" : targetType) {
            case "REVIEW" -> review(targetId, contentVersion);
            case "MESSAGE" -> message(targetId, contentVersion);
            default -> throw new IllegalArgumentException(
                    "unknown report target type: " + targetType);
        };
    }

    @Override
    public long shopIdFor(String targetType, long targetId) {
        return switch (targetType == null ? "" : targetType) {
            case "REVIEW" -> requireShop("SELECT shop_id FROM review WHERE id = ?",
                    targetId, "review");
            case "MESSAGE" -> requireShop("SELECT c.shop_id FROM conversation_message m"
                    + " JOIN conversation c ON c.id = m.conversation_id WHERE m.id = ?",
                    targetId, "message");
            default -> throw new IllegalArgumentException(
                    "unknown report target type: " + targetType);
        };
    }

    @Override
    public EvidenceContent content(String targetType, long targetId) {
        return switch (targetType == null ? "" : targetType) {
            case "REVIEW" -> jdbc.query(
                    "SELECT id, subject_id, order_id, line_id, shop_id, rating, text, status,"
                            + " merchant_reply, version, created_at FROM review WHERE id = ?",
                    rs -> {
                        if (!rs.next()) {
                            return null;
                        }
                        java.util.Map<String, Object> attributes = new java.util.LinkedHashMap<>();
                        attributes.put("subjectId", rs.getString("subject_id"));
                        attributes.put("orderId", rs.getLong("order_id"));
                        attributes.put("lineId", rs.getLong("line_id"));
                        attributes.put("shopId", rs.getLong("shop_id"));
                        attributes.put("rating", rs.getInt("rating"));
                        attributes.put("status", rs.getString("status"));
                        attributes.put("merchantReply", rs.getString("merchant_reply"));
                        attributes.put("version", rs.getLong("version"));
                        attributes.put("createdAt", rs.getTimestamp("created_at").toInstant().toString());
                        return new EvidenceContent("REVIEW", targetId, rs.getString("text"),
                                attributes);
                    }, targetId);
            case "MESSAGE" -> jdbc.query(
                    "SELECT m.id, m.conversation_id, m.sequence_no, m.sender_subject_id, m.body,"
                            + " m.created_at, c.shop_id, c.status AS conversation_status"
                            + " FROM conversation_message m JOIN conversation c"
                            + " ON c.id = m.conversation_id WHERE m.id = ?",
                    rs -> {
                        if (!rs.next()) {
                            return null;
                        }
                        java.util.Map<String, Object> attributes = new java.util.LinkedHashMap<>();
                        attributes.put("subjectId", rs.getString("sender_subject_id"));
                        attributes.put("conversationId", rs.getLong("conversation_id"));
                        attributes.put("sequence", rs.getLong("sequence_no"));
                        attributes.put("shopId", rs.getLong("shop_id"));
                        attributes.put("conversationStatus", rs.getString("conversation_status"));
                        attributes.put("version", 1L);
                        attributes.put("createdAt", rs.getTimestamp("created_at").toInstant().toString());
                        return new EvidenceContent("MESSAGE", targetId, rs.getString("body"),
                                attributes);
                    }, targetId);
            default -> throw new IllegalArgumentException(
                    "unknown report target type: " + targetType);
        };
    }

    private long requireShop(String sql, long targetId, String kind) {
        Long shopId = jdbc.query(sql, rs -> rs.next() ? rs.getLong(1) : null, targetId);
        if (shopId == null) {
            throw new IllegalArgumentException("no " + kind + " " + targetId);
        }
        return shopId;
    }

    /**
     * A review at the version the reporter saw.
     *
     * <p>Refused when the review has moved on: the caller names the version they
     * read, and a mismatch means the report is about a version that is no longer
     * the stored one — which is exactly when capturing it silently would make
     * the adjudicator judge different text.
     */
    private String review(long reviewId, long contentVersion) {
        Long stored = jdbc.query(
                "SELECT version FROM review WHERE id = ?",
                rs -> rs.next() ? rs.getLong(1) : null, reviewId);
        if (stored == null) {
            throw new IllegalArgumentException("no review " + reviewId);
        }
        if (stored != contentVersion) {
            throw new IllegalStateException("review " + reviewId + " is at version " + stored
                    + ", not " + contentVersion + "; reload before reporting");
        }
        return "review:" + reviewId + ":v" + contentVersion;
    }

    /**
     * A message. Its body is immutable once sent, so it has one version.
     *
     * <p>A message the reporter names at any version other than 1 is refused:
     * there is no v2 of a stored message, and accepting one would record a
     * reference to content that never existed.
     */
    private String message(long messageId, long contentVersion) {
        Long sequence = jdbc.query(
                "SELECT sequence_no FROM conversation_message WHERE id = ?",
                rs -> rs.next() ? rs.getLong(1) : null, messageId);
        if (sequence == null) {
            throw new IllegalArgumentException("no message " + messageId);
        }
        if (contentVersion != 1L) {
            throw new IllegalStateException("message " + messageId + " is immutable; its version"
                    + " is 1, not " + contentVersion);
        }
        return "message:" + messageId + ":seq" + sequence;
    }
}
