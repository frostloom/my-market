package com.frostloom.market.social;

import com.frostloom.market.merchant.ForbiddenException;
import java.sql.PreparedStatement;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.Collection;
import java.util.Collections;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Set;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Social features around reviews and customer activity: votes, threaded
 * replies, follows and product footprints.
 *
 * <p>All methods derive the acting subject from their caller; none accepts a
 * subject id from a request payload. Display names and avatars are read from
 * {@code customer_profile} when present, with a stable fallback label.
 */
public final class JdbcCustomerSocialStore {

    private static final String REVIEW = "REVIEW";
    private static final String REPLY = "REPLY";

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;

    public JdbcCustomerSocialStore(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.transaction = new TransactionTemplate(new DataSourceTransactionManager(dataSource));
    }

    // ------------------------------------------------------------------
    // Profiles (display name / avatar lookup)
    // ------------------------------------------------------------------

    public Profile profile(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            return new Profile("", "", "");
        }
        List<Profile> rows = jdbc.query(
                "SELECT subject_id, display_name, avatar_url FROM customer_profile"
                        + " WHERE subject_id = ?",
                (rs, n) -> new Profile(rs.getString("subject_id"),
                        rs.getString("display_name"), rs.getString("avatar_url")),
                subjectId);
        return rows.stream().findFirst().orElse(new Profile(subjectId, "", ""));
    }

    public Map<String, Profile> profiles(Collection<String> subjectIds) {
        if (subjectIds == null || subjectIds.isEmpty()) {
            return Map.of();
        }
        List<String> ids = new ArrayList<>(new LinkedHashSet<>(subjectIds));
        String marks = String.join(",", Collections.nCopies(ids.size(), "?"));
        Map<String, Profile> result = new LinkedHashMap<>();
        jdbc.query("SELECT subject_id, display_name, avatar_url FROM customer_profile"
                        + " WHERE subject_id IN (" + marks + ")",
                rs -> {
                    String id = rs.getString("subject_id");
                    result.put(id, new Profile(id, rs.getString("display_name"),
                            rs.getString("avatar_url")));
                }, ids.toArray());
        return result;
    }

    /** Prefer the live profile display name, then the snapshot stored with the reply. */
    private static String liveLabel(Profile profile, String snapshot, String subjectId) {
        if (profile != null && profile.displayName() != null && !profile.displayName().isBlank()) {
            return profile.displayName();
        }
        if (snapshot != null && !snapshot.isBlank()) {
            return snapshot;
        }
        return label(new Profile(subjectId, "", ""));
    }

    /** A non-blank display label for a subject, falling back to a short user tag. */
    public static String label(Profile profile) {
        if (profile != null && profile.displayName() != null
                && !profile.displayName().isBlank()) {
            return profile.displayName();
        }
        String id = profile == null ? "" : profile.subjectId();
        if (id == null || id.isBlank()) {
            return "好物用户";
        }
        String compact = id.replace("-", "");
        String suffix = compact.length() <= 4
                ? compact : compact.substring(compact.length() - 4);
        return "用户" + suffix;
    }

    // ------------------------------------------------------------------
    // Votes
    // ------------------------------------------------------------------

    public VoteCounts voteOnReview(long reviewId, String subjectId, String vote) {
        return vote(REVIEW, reviewId, subjectId, vote);
    }

    public VoteCounts voteOnReply(long replyId, String subjectId, String vote) {
        return vote(REPLY, replyId, subjectId, vote);
    }

    private VoteCounts vote(String targetType, long targetId, String subjectId, String rawVote) {
        requireSubject(subjectId);
        requirePositive(targetId, "targetId");
        String vote = normalizeVote(rawVote);
        assertVotableTarget(targetType, targetId);
        if (vote == null) {
            jdbc.update("DELETE FROM comment_vote WHERE target_type = ? AND target_id = ?"
                    + " AND subject_id = ?", targetType, targetId, subjectId);
        } else {
            jdbc.update("INSERT INTO comment_vote (target_type, target_id, subject_id, vote)"
                            + " VALUES (?, ?, ?, ?)"
                            + " ON DUPLICATE KEY UPDATE vote = VALUES(vote),"
                            + " updated_at = CURRENT_TIMESTAMP",
                    targetType, targetId, subjectId, "like".equals(vote) ? 1 : -1);
        }
        return voteCounts(targetType, List.of(targetId), subjectId)
                .getOrDefault(targetId, new VoteCounts(0, 0, null));
    }

    public Map<Long, VoteCounts> voteCounts(String targetType, Collection<Long> targetIds,
            String viewer) {
        Map<Long, long[]> totals = new HashMap<>();
        Map<Long, String> viewerVotes = new HashMap<>();
        List<Long> ids = new ArrayList<>(new LinkedHashSet<>(targetIds == null
                ? List.of() : targetIds));
        if (ids.isEmpty()) {
            return Map.of();
        }
        String marks = String.join(",", Collections.nCopies(ids.size(), "?"));
        List<Object> params = new ArrayList<>();
        params.add(targetType);
        params.addAll(ids);
        jdbc.query("SELECT target_id, vote, COUNT(*) AS total FROM comment_vote"
                        + " WHERE target_type = ? AND target_id IN (" + marks + ")"
                        + " GROUP BY target_id, vote",
                rs -> {
                    long id = rs.getLong("target_id");
                    int vote = rs.getInt("vote");
                    long[] pair = totals.computeIfAbsent(id, k -> new long[2]);
                    if (vote > 0) {
                        pair[0] = rs.getLong("total");
                    } else {
                        pair[1] = rs.getLong("total");
                    }
                }, params.toArray());
        if (viewer != null && !viewer.isBlank()) {
            List<Object> viewerParams = new ArrayList<>();
            viewerParams.add(targetType);
            viewerParams.add(viewer);
            viewerParams.addAll(ids);
            jdbc.query("SELECT target_id, vote FROM comment_vote WHERE target_type = ?"
                            + " AND subject_id = ? AND target_id IN (" + marks + ")",
                    rs -> {
                        long id = rs.getLong("target_id");
                        viewerVotes.put(id, rs.getInt("vote") > 0 ? "like" : "dislike");
                    }, viewerParams.toArray());
        }
        Map<Long, VoteCounts> result = new LinkedHashMap<>();
        for (Long id : ids) {
            long[] pair = totals.getOrDefault(id, new long[2]);
            result.put(id, new VoteCounts(pair[0], pair[1], viewerVotes.get(id)));
        }
        return result;
    }

    public VoteCounts voteCountFor(String targetType, long targetId, String viewer) {
        return voteCounts(targetType, List.of(targetId), viewer)
                .getOrDefault(targetId, new VoteCounts(0, 0, null));
    }

    private void assertVotableTarget(String targetType, long targetId) {
        Integer count;
        if (REVIEW.equals(targetType)) {
            count = jdbc.queryForObject(
                    "SELECT COUNT(*) FROM review WHERE id = ? AND status = 'PUBLISHED'",
                    Integer.class, targetId);
        } else if (REPLY.equals(targetType)) {
            count = jdbc.queryForObject(
                    "SELECT COUNT(*) FROM review_reply r JOIN review v ON v.id = r.review_id"
                            + " WHERE r.id = ? AND v.status = 'PUBLISHED'",
                    Integer.class, targetId);
        } else {
            throw new IllegalArgumentException("unknown vote target: " + targetType);
        }
        if (count == null || count == 0) {
            throw new NoSuchElementException("no published " + targetType.toLowerCase()
                    + " " + targetId);
        }
    }

    private static String normalizeVote(String rawVote) {
        if (rawVote == null || rawVote.isBlank()) {
            return null;
        }
        String vote = rawVote.trim().toLowerCase();
        if ("like".equals(vote) || "dislike".equals(vote)) {
            return vote;
        }
        throw new IllegalArgumentException("vote must be like, dislike or blank");
    }

    // ------------------------------------------------------------------
    // Replies
    // ------------------------------------------------------------------

    public Reply addReply(long reviewId, Long parentReplyId, String subjectId, String body) {
        requireSubject(subjectId);
        requirePositive(reviewId, "reviewId");
        String text = body == null ? "" : body.trim();
        if (text.isEmpty()) {
            throw new IllegalArgumentException("reply content must not be blank");
        }
        if (text.length() > 2000) {
            throw new IllegalArgumentException("reply content must be at most 2000 characters");
        }
        Integer published = jdbc.queryForObject(
                "SELECT COUNT(*) FROM review WHERE id = ? AND status = 'PUBLISHED'",
                Integer.class, reviewId);
        if (published == null || published == 0) {
            throw new NoSuchElementException("no published review " + reviewId);
        }
        String replyToId = null;
        String replyToName = null;
        if (parentReplyId != null) {
            List<String[]> parents = jdbc.query(
                    "SELECT review_id, author_subject_id, author_name FROM review_reply"
                            + " WHERE id = ?",
                    (rs, n) -> new String[] {String.valueOf(rs.getLong("review_id")),
                            rs.getString("author_subject_id"), rs.getString("author_name")},
                    parentReplyId);
            if (parents.isEmpty()) {
                throw new NoSuchElementException("no reply " + parentReplyId);
            }
            String[] parent = parents.get(0);
            if (Long.parseLong(parent[0]) != reviewId) {
                throw new IllegalArgumentException("parent reply " + parentReplyId
                        + " belongs to another review");
            }
            replyToId = parent[1];
            replyToName = parent[2];
        }
        String authorName = label(profile(subjectId));
        final Long finalParent = parentReplyId;
        final String finalReplyToId = replyToId;
        final String finalReplyToName = replyToName;
        Long inserted = transaction.execute(status -> {
            KeyHolder keys = new GeneratedKeyHolder();
            jdbc.update(connection -> {
                PreparedStatement statement = connection.prepareStatement(
                        "INSERT INTO review_reply (review_id, parent_reply_id, author_subject_id,"
                                + " author_name, body) VALUES (?, ?, ?, ?, ?)",
                        Statement.RETURN_GENERATED_KEYS);
                statement.setLong(1, reviewId);
                if (finalParent == null) {
                    statement.setNull(2, java.sql.Types.BIGINT);
                } else {
                    statement.setLong(2, finalParent);
                }
                statement.setString(3, subjectId);
                statement.setString(4, authorName);
                statement.setString(5, text);
                return statement;
            }, keys);
            return keys.getKey().longValue();
        });
        long id = inserted == null ? 0L : inserted;
        Profile author = profile(subjectId);
        return new Reply(id, reviewId, finalParent, subjectId, authorName,
                author.avatarUrl() == null ? "" : author.avatarUrl(), finalReplyToId,
                finalReplyToName, text, instantOf(id, "review_reply"), new VoteCounts(0, 0, null));
    }

    public List<Reply> repliesFor(long reviewId, String viewer) {
        return repliesForReviews(List.of(reviewId), viewer).getOrDefault(reviewId, List.of());
    }

    public Map<Long, List<Reply>> repliesForReviews(Collection<Long> reviewIds, String viewer) {
        List<Long> ids = new ArrayList<>(new LinkedHashSet<>(reviewIds == null
                ? List.of() : reviewIds));
        Map<Long, List<Reply>> grouped = new LinkedHashMap<>();
        for (Long id : ids) {
            grouped.put(id, new ArrayList<>());
        }
        if (ids.isEmpty()) {
            return grouped;
        }
        String marks = String.join(",", Collections.nCopies(ids.size(), "?"));
        List<Object> params = new ArrayList<>(ids);
        List<RawReply> rows = new ArrayList<>();
        jdbc.query("SELECT r.id, r.review_id, r.parent_reply_id, r.author_subject_id,"
                        + " r.author_name, r.body, r.created_at,"
                        + " p.author_subject_id AS parent_author, p.author_name AS parent_name"
                        + " FROM review_reply r"
                        + " LEFT JOIN review_reply p ON p.id = r.parent_reply_id"
                        + " WHERE r.review_id IN (" + marks + ") ORDER BY r.id ASC",
                rs -> {
                    Long parentId = rs.getObject("parent_reply_id") == null
                            ? null : rs.getLong("parent_reply_id");
                    java.sql.Timestamp created = rs.getTimestamp("created_at");
                    rows.add(new RawReply(rs.getLong("id"), rs.getLong("review_id"), parentId,
                            rs.getString("author_subject_id"), rs.getString("author_name"),
                            rs.getString("body"),
                            created == null ? null : created.toInstant().toString(),
                            rs.getString("parent_author"), rs.getString("parent_name")));
                }, params.toArray());
        List<Long> replyIds = rows.stream().map(RawReply::id).toList();
        Map<Long, VoteCounts> votes = voteCounts(REPLY, replyIds, viewer);
        List<String> profileSubjects = new ArrayList<>();
        for (RawReply row : rows) {
            profileSubjects.add(row.authorId());
            if (row.replyToId() != null && !row.replyToId().isBlank()) {
                profileSubjects.add(row.replyToId());
            }
        }
        Map<String, Profile> profileMap = profiles(profileSubjects);
        Map<Long, Reply> byId = new LinkedHashMap<>();
        for (RawReply row : rows) {
            Profile author = profileMap.get(row.authorId());
            String avatar = author == null || author.avatarUrl() == null
                    ? "" : author.avatarUrl();
            String name = liveLabel(author, row.authorName(), row.authorId());
            String replyToName = row.replyToId() == null ? row.replyToName()
                    : liveLabel(profileMap.get(row.replyToId()), row.replyToName(), row.replyToId());
            Reply reply = new Reply(row.id(), row.reviewId(), row.parentId(), row.authorId(),
                    name, avatar, row.replyToId(), replyToName, row.body(), row.createdAt(),
                    votes.getOrDefault(row.id(), new VoteCounts(0, 0, null)));
            byId.put(reply.id(), reply);
            grouped.computeIfAbsent(reply.reviewId(), k -> new ArrayList<>()).add(reply);
        }
        return grouped;
    }

    public boolean replyExists(long replyId) {
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM review_reply WHERE id = ?", Integer.class, replyId);
        return count != null && count > 0;
    }

    public void deleteReply(long replyId, String subjectId) {
        requireSubject(subjectId);
        List<Map<String, Object>> rows = jdbc.queryForList(
                "SELECT review_id, author_subject_id FROM review_reply WHERE id = ?", replyId);
        if (rows.isEmpty()) {
            throw new NoSuchElementException("no reply " + replyId);
        }
        String author = String.valueOf(rows.get(0).get("author_subject_id"));
        if (!author.equals(subjectId)) {
            throw new ForbiddenException(subjectId + " is not the author of reply " + replyId);
        }
        long reviewId = ((Number) rows.get(0).get("review_id")).longValue();
        transaction.execute(status -> {
            // Collect this reply and all descendants so no orphaned label remains.
            List<long[]> links = jdbc.query(
                    "SELECT id, COALESCE(parent_reply_id, 0) FROM review_reply"
                            + " WHERE review_id = ?",
                    (rs, n) -> new long[] {rs.getLong(1), rs.getLong(2)}, reviewId);
            Set<Long> removed = new LinkedHashSet<>();
            removed.add(replyId);
            boolean grew = true;
            while (grew) {
                grew = false;
                for (long[] link : links) {
                    if (removed.contains(link[1]) && removed.add(link[0])) {
                        grew = true;
                    }
                }
            }
            String marks = String.join(",", Collections.nCopies(removed.size(), "?"));
            jdbc.update("DELETE FROM comment_vote WHERE target_type = 'REPLY' AND target_id IN ("
                    + marks + ")", removed.toArray());
            jdbc.update("DELETE FROM review_reply WHERE id IN (" + marks + ")",
                    removed.toArray());
            return null;
        });
    }

    // ------------------------------------------------------------------
    // Follows
    // ------------------------------------------------------------------

    public List<Follow> following(String follower) {
        requireSubject(follower);
        List<Follow> rows = jdbc.query(
                "SELECT followee_subject_id, followee_display_name, created_at"
                        + " FROM customer_follow WHERE follower_subject_id = ?"
                        + " ORDER BY created_at DESC, followee_subject_id ASC",
                (rs, n) -> new Follow(rs.getString("followee_subject_id"),
                        rs.getString("followee_display_name"),
                        ts(rs.getTimestamp("created_at"))),
                follower);
        return withLiveNames(rows);
    }

    public List<Follow> followers(String followee) {
        requireSubject(followee);
        List<Follow> rows = jdbc.query(
                "SELECT follower_subject_id, created_at FROM customer_follow"
                        + " WHERE followee_subject_id = ? ORDER BY created_at DESC",
                (rs, n) -> new Follow(rs.getString("follower_subject_id"), "", 
                        ts(rs.getTimestamp("created_at"))),
                followee);
        return withLiveNames(rows);
    }

    private List<Follow> withLiveNames(List<Follow> rows) {
        Map<String, Profile> map = profiles(rows.stream().map(Follow::subjectId).toList());
        List<Follow> result = new ArrayList<>();
        for (Follow row : rows) {
            Profile live = map.get(row.subjectId());
            String name = live != null && live.displayName() != null
                    && !live.displayName().isBlank()
                    ? live.displayName()
                    : (row.displayName() == null || row.displayName().isBlank()
                            ? label(new Profile(row.subjectId(), "", "")) : row.displayName());
            result.add(new Follow(row.subjectId(), name, row.followedAt()));
        }
        return result;
    }

    public boolean isFollowing(String follower, String followee) {
        requireSubject(follower);
        requireSubject(followee);
        Integer count = jdbc.queryForObject(
                "SELECT COUNT(*) FROM customer_follow WHERE follower_subject_id = ?"
                        + " AND followee_subject_id = ?",
                Integer.class, follower, followee);
        return count != null && count > 0;
    }

    public Follow follow(String follower, String followee, String requestedName) {
        requireSubject(follower);
        requireSubject(followee);
        if (follower.equals(followee)) {
            throw new IllegalArgumentException("a customer cannot follow themselves");
        }
        String name = requestedName == null ? "" : requestedName.trim();
        if (name.length() > 128) {
            throw new IllegalArgumentException("displayName must be at most 128 characters");
        }
        Profile live = profile(followee);
        if (live.displayName() != null && !live.displayName().isBlank()) {
            name = live.displayName();
        }
        jdbc.update("INSERT INTO customer_follow (follower_subject_id, followee_subject_id,"
                        + " followee_display_name) VALUES (?, ?, ?)"
                        + " ON DUPLICATE KEY UPDATE followee_display_name = CASE"
                        + " WHEN VALUES(followee_display_name) = '' THEN followee_display_name"
                        + " ELSE VALUES(followee_display_name) END",
                follower, followee, name);
        List<Follow> rows = jdbc.query(
                "SELECT followee_display_name, created_at FROM customer_follow"
                        + " WHERE follower_subject_id = ? AND followee_subject_id = ?",
                (rs, n) -> new Follow(followee, rs.getString("followee_display_name"),
                        ts(rs.getTimestamp("created_at"))),
                follower, followee);
        return withLiveNames(rows).stream().findFirst()
                .orElse(new Follow(followee, name, java.time.Instant.now().toString()));
    }

    public void unfollow(String follower, String followee) {
        requireSubject(follower);
        requireSubject(followee);
        jdbc.update("DELETE FROM customer_follow WHERE follower_subject_id = ?"
                + " AND followee_subject_id = ?", follower, followee);
    }

    public FollowStats followStats(String subjectId) {
        requireSubject(subjectId);
        Long following = jdbc.queryForObject(
                "SELECT COUNT(*) FROM customer_follow WHERE follower_subject_id = ?",
                Long.class, subjectId);
        Long followers = jdbc.queryForObject(
                "SELECT COUNT(*) FROM customer_follow WHERE followee_subject_id = ?",
                Long.class, subjectId);
        return new FollowStats(following == null ? 0 : following,
                followers == null ? 0 : followers);
    }

    // ------------------------------------------------------------------
    // Footprints
    // ------------------------------------------------------------------

    public List<Footprint> footprints(String subjectId, int limit) {
        requireSubject(subjectId);
        int bounded = Math.max(1, Math.min(limit, 200));
        return jdbc.query(
                "SELECT product_id, view_count, viewed_at FROM customer_footprint"
                        + " WHERE subject_id = ? ORDER BY viewed_at DESC, product_id DESC"
                        + " LIMIT ?",
                (rs, n) -> new Footprint(rs.getLong("product_id"), rs.getInt("view_count"),
                        ts(rs.getTimestamp("viewed_at"))),
                subjectId, bounded);
    }

    public Footprint recordFootprint(String subjectId, long productId) {
        requireSubject(subjectId);
        requirePositive(productId, "productId");
        jdbc.update("INSERT INTO customer_footprint (subject_id, product_id, view_count, viewed_at)"
                        + " VALUES (?, ?, 1, CURRENT_TIMESTAMP)"
                        + " ON DUPLICATE KEY UPDATE view_count = view_count + 1,"
                        + " viewed_at = CURRENT_TIMESTAMP",
                subjectId, productId);
        List<Footprint> rows = jdbc.query(
                "SELECT product_id, view_count, viewed_at FROM customer_footprint"
                        + " WHERE subject_id = ? AND product_id = ?",
                (rs, n) -> new Footprint(rs.getLong("product_id"), rs.getInt("view_count"),
                        ts(rs.getTimestamp("viewed_at"))),
                subjectId, productId);
        return rows.get(0);
    }

    public void removeFootprint(String subjectId, long productId) {
        requireSubject(subjectId);
        requirePositive(productId, "productId");
        jdbc.update("DELETE FROM customer_footprint WHERE subject_id = ? AND product_id = ?",
                subjectId, productId);
    }

    public void clearFootprints(String subjectId) {
        requireSubject(subjectId);
        jdbc.update("DELETE FROM customer_footprint WHERE subject_id = ?", subjectId);
    }

    // ------------------------------------------------------------------
    // Helpers and response records
    // ------------------------------------------------------------------

    private static void requireSubject(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
    }

    private static void requirePositive(long value, String name) {
        if (value <= 0) {
            throw new IllegalArgumentException(name + " must be positive");
        }
    }

    private static String ts(java.sql.Timestamp timestamp) {
        return timestamp == null ? "" : timestamp.toInstant().toString();
    }

    private String instantOf(long id, String table) {
        java.sql.Timestamp created = jdbc.queryForObject(
                "SELECT created_at FROM " + table + " WHERE id = ?", java.sql.Timestamp.class, id);
        return ts(created);
    }

    public record Profile(String subjectId, String displayName, String avatarUrl) {
    }

    public record VoteCounts(long likeCount, long dislikeCount, String userVote) {
    }

    public record Reply(long id, long reviewId, Long parentReplyId, String authorId,
            String authorName, String authorAvatar, String replyToId, String replyToName,
            String content, String createdAt, VoteCounts votes) {
    }

    private record RawReply(long id, long reviewId, Long parentId, String authorId,
            String authorName, String body, String createdAt, String replyToId,
            String replyToName) {
    }

    public record Follow(String subjectId, String displayName, String followedAt) {
    }

    public record FollowStats(long following, long followers) {
    }

    public record Footprint(long productId, int viewCount, String viewedAt) {
    }
}
