package com.frostloom.market.analytics;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.frostloom.market.marketing.JdbcCouponStore;
import com.frostloom.market.messaging.Conversation;
import com.frostloom.market.messaging.JdbcMessagingStore;
import com.frostloom.market.review.JdbcReviewStore;
import com.frostloom.market.review.Review;
import com.frostloom.market.review.ReviewEligibility;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.transaction.support.TransactionTemplate;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Coupon and review facts against a real MySQL.
 *
 * <p>Each test pins that the fact row commits with the transition it
 * describes, carries the catalogue's stable payload anchors, and does not
 * duplicate on a retried command.
 */
@Testcontainers
class AnalyticsOutboxPersistenceTest {

    private static final ObjectMapper JSON = new ObjectMapper();

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static DriverManagerDataSource dataSource;
    private static JdbcTemplate jdbc;

    @BeforeAll
    static void setUp() throws Exception {
        for (String migration : new String[] {
                "db/migration/V3__coupons_welfare.sql",
                "db/migration/V4__review_messaging_governance.sql",
                "db/migration/V12__review_images.sql",
                "db/migration/V18__review_social_and_customer_activity.sql",
                "db/migration/V7__analytics_outbox.sql"}) {
            apply(migration);
        }
        dataSource = new DriverManagerDataSource(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        dataSource.setDriverClassName("com.mysql.cj.jdbc.Driver");
        jdbc = new JdbcTemplate(dataSource);
    }

    @Test
    void theOutboxDeduplicatesByStableEventIdAndRollsBackWithItsTransaction() {
        JdbcAnalyticsFactOutbox outbox = new JdbcAnalyticsFactOutbox(dataSource);
        AnalyticsFact fact = CommerceFacts.paymentSucceeded(7001L, 8001L, "buyer-1", 1990L,
                "RMB", true, Instant.parse("2026-12-15T10:00:00Z"));

        outbox.record(fact);
        outbox.record(fact);

        assertEquals(1, count("event_id = ?", fact.eventId()));
        assertEquals("PENDING", jdbc.queryForObject(
                "SELECT status FROM analytics_outbox WHERE event_id = ?", String.class,
                fact.eventId()));

        AnalyticsFact rolledBack = CommerceFacts.paymentSucceeded(7002L, 8002L, "buyer-1", 1990L,
                "RMB", true, Instant.parse("2026-12-15T10:00:00Z"));
        TransactionTemplate transaction = new TransactionTemplate(
                new DataSourceTransactionManager(dataSource));
        transaction.executeWithoutResult(status -> {
            outbox.record(rolledBack);
            status.setRollbackOnly();
        });
        assertEquals(0, count("event_id = ?", rolledBack.eventId()),
                "a rolled-back business transaction must not leave a committed fact");
    }

    @Test
    void aClaimEmitsCouponClaimedAndARedeemEmitsCouponRedeemed() throws Exception {
        JdbcCouponStore coupons = new JdbcCouponStore(dataSource,
                new JdbcAnalyticsFactOutbox(dataSource));
        long templateId = coupons.insertTemplate("满 100 减 5", 500L, 1, 5,
                Instant.parse("2026-01-01T00:00:00Z"), Instant.parse("2027-01-01T00:00:00Z"), false);

        long instanceId = coupons.insert("buyer-" + System.nanoTime(), templateId, "claim-1");
        String subject = jdbc.queryForObject(
                "SELECT subject_id FROM coupon_instance WHERE id = ?", String.class, instanceId);

        List<String> claimed = envelopes("CouponClaimed");
        assertEquals(1, claimed.size());
        JsonNode claimPayload = JSON.readTree(claimed.get(0)).get("payload");
        assertEquals(Long.toString(instanceId), claimPayload.get("coupon_instance_id").asText());
        assertEquals(Long.toString(templateId), claimPayload.get("coupon_template_id").asText());
        assertEquals(subject, claimPayload.get("subject_id").asText());
        assertEquals(subject, claimPayload.get("actor_key").asText());
        assertEquals("0", claimPayload.get("shop_id").asText());

        assertTrue(coupons.lock(instanceId, 9101L, "op-1"));
        assertTrue(coupons.redeem(instanceId, 9101L));
        // A redelivered redemption is a no-op and writes no second fact.
        assertFalse(coupons.redeem(instanceId, 9101L));

        List<String> redeemed = envelopes("CouponRedeemed");
        assertEquals(1, redeemed.size());
        JsonNode redeemPayload = JSON.readTree(redeemed.get(0)).get("payload");
        assertEquals(Long.toString(instanceId), redeemPayload.get("coupon_instance_id").asText());
        assertEquals("9101", redeemPayload.get("checkout_id").asText());
        assertEquals(Long.toString(templateId), redeemPayload.get("coupon_template_id").asText());
        assertEquals(500L, redeemPayload.get("discount_rmb_minor").asLong());
        assertEquals(1, count("event_type = 'CouponRedeemed'"));
    }

    @Test
    void aReviewSubmissionEmitsReviewSubmittedWithoutReviewText() throws Exception {
        JdbcReviewStore reviews = new JdbcReviewStore(dataSource,
                new JdbcAnalyticsFactOutbox(dataSource));
        String subject = "review-buyer-" + System.nanoTime();
        Review review = new Review(0L, subject, 7201L, 31L, 11L, 5,
                "private review text that must not leave mysql", true,
                Review.PENDING_MODERATION, null, 1L, "cmd-1", "");

        long reviewId = reviews.insert(review,
                new ReviewEligibility(9001L, 2, 42L, "delivered-line:7201:31"));
        long replay = reviews.insert(review,
                new ReviewEligibility(9001L, 2, 42L, "delivered-line:7201:31"));
        assertEquals(reviewId, replay);

        List<String> submitted = envelopes("ReviewSubmitted");
        assertEquals(1, submitted.size());
        assertFalse(submitted.get(0).contains("private review text"));
        JsonNode envelope = JSON.readTree(submitted.get(0));
        JsonNode payload = envelope.get("payload");
        assertEquals("9001", envelope.get("business_id").asText());
        assertEquals(Long.toString(reviewId), payload.get("review_id").asText());
        assertEquals("9001", payload.get("merchant_order_id").asText());
        assertEquals(2, payload.get("lineNo").asInt());
        assertEquals(subject, payload.get("subject_id").asText());
        assertEquals("11", payload.get("shop_id").asText());
        assertEquals("42", payload.get("product_id").asText());
        assertEquals("delivered-line:7201:31", payload.get("eligibility_reference").asText());
    }

    @Test
    void couponReleaseEmitsCouponReleasedWithResultingStatusAndReplayIsIgnored()
            throws Exception {
        JdbcCouponStore writer = new JdbcCouponStore(dataSource);
        long templateId = writer.insertTemplate("release-" + System.nanoTime(), 300L, 1, 5,
                Instant.parse("2026-01-01T00:00:00Z"), Instant.parse("2027-01-01T00:00:00Z"),
                false);
        String subject = "release-buyer-" + System.nanoTime();
        long availableId = writer.insert(subject, templateId, "release-claim-a");
        assertTrue(writer.lock(availableId, 9301L, "lock-a"));
        JdbcCouponStore coupons = new JdbcCouponStore(dataSource,
                new JdbcAnalyticsFactOutbox(dataSource),
                Clock.fixed(Instant.parse("2026-12-15T12:00:00Z"), ZoneOffset.UTC));

        coupons.release(availableId, 9301L, false);
        coupons.release(availableId, 9301L, false);

        String releasedEventId = "CouponReleased:" + availableId + ":9301";
        assertEquals(1, count("event_id = ?", releasedEventId));
        assertEquals("AVAILABLE", jdbc.queryForObject(
                "SELECT status FROM coupon_instance WHERE id = ?", String.class, availableId));
        JsonNode releasedEnvelope = JSON.readTree(envelopeOf(releasedEventId));
        assertEquals("CouponReleased", releasedEnvelope.get("type").asText());
        assertEquals("2026-12-15T12:00:00Z", releasedEnvelope.get("occurred_at").asText());
        JsonNode releasedPayload = releasedEnvelope.get("payload");
        assertEquals("AVAILABLE", releasedPayload.get("released_status").asText());
        assertEquals("9301", releasedPayload.get("checkout_id").asText());
        assertEquals(Long.toString(templateId),
                releasedPayload.get("coupon_template_id").asText());
        assertEquals("0", releasedPayload.get("shop_id").asText());
        assertEquals(subject, releasedPayload.get("subject_id").asText());
        assertEquals(subject, releasedPayload.get("actor_key").asText());

        long expiredId = writer.insert("release-buyer-" + System.nanoTime(), templateId,
                "release-claim-b");
        assertTrue(writer.lock(expiredId, 9302L, "lock-b"));
        coupons.release(expiredId, 9302L, true);
        String expiredEventId = "CouponReleased:" + expiredId + ":9302";
        assertEquals(1, count("event_id = ?", expiredEventId));
        assertEquals("EXPIRED", jdbc.queryForObject(
                "SELECT status FROM coupon_instance WHERE id = ?", String.class, expiredId));
        assertEquals("EXPIRED", JSON.readTree(envelopeOf(expiredEventId)).get("payload")
                .get("released_status").asText());
    }

    @Test
    void reviewModerationEmitsOneFactPerConditionalVersionTransition() throws Exception {
        JdbcReviewStore reviews = new JdbcReviewStore(dataSource,
                new JdbcAnalyticsFactOutbox(dataSource),
                Clock.fixed(Instant.parse("2026-12-15T12:10:00Z"), ZoneOffset.UTC));
        String subject = "mod-buyer-" + System.nanoTime();
        long publishedId = reviews.insert(new Review(0L, subject, 7301L, 41L, 11L, 5,
                "private moderated text must not leak", true, Review.PENDING_MODERATION, null,
                1L, "mod-cmd-" + System.nanoTime(), ""));
        assertTrue(reviews.moveStatus(publishedId, Review.PENDING_MODERATION,
                Review.PUBLISHED, 1L));
        assertTrue(reviews.moveStatus(publishedId, Review.PUBLISHED, Review.HIDDEN, 2L));
        assertFalse(reviews.moveStatus(publishedId, Review.PUBLISHED, Review.HIDDEN, 2L));

        String firstEventId = "ReviewModerated:" + publishedId + ":2";
        String secondEventId = "ReviewModerated:" + publishedId + ":3";
        assertEquals(1, count("event_id = ?", firstEventId));
        assertEquals(1, count("event_id = ?", secondEventId));
        String firstJson = envelopeOf(firstEventId);
        assertFalse(firstJson.contains("private moderated text"));
        JsonNode firstEnvelope = JSON.readTree(firstJson);
        assertEquals("ReviewModerated", firstEnvelope.get("type").asText());
        assertEquals("commerce/review", firstEnvelope.get("domain_owner").asText());
        assertEquals("review:" + publishedId + ":status:2",
                firstEnvelope.get("idempotency_key").asText());
        assertEquals("2", firstEnvelope.get("aggregate_version").asText());
        assertEquals("2026-12-15T12:10:00Z", firstEnvelope.get("occurred_at").asText());
        JsonNode firstPayload = firstEnvelope.get("payload");
        assertEquals(Long.toString(publishedId), firstPayload.get("review_id").asText());
        assertEquals("review:" + publishedId + ":status:2",
                firstPayload.get("decision_id").asText());
        assertEquals("PUBLISHED", firstPayload.get("status").asText());
        assertEquals(2L, firstPayload.get("version").asLong());
        JsonNode secondPayload = JSON.readTree(envelopeOf(secondEventId)).get("payload");
        assertEquals("HIDDEN", secondPayload.get("status").asText());
        assertEquals(3L, secondPayload.get("version").asLong());

        long rejectedId = reviews.insert(new Review(0L, subject, 7301L, 42L, 11L, 4,
                "second review text", true, Review.PENDING_MODERATION, null, 1L,
                "mod-cmd-" + System.nanoTime(), ""));
        assertTrue(reviews.moveStatus(rejectedId, Review.PENDING_MODERATION, Review.REJECTED,
                1L));
        assertEquals("REJECTED", JSON.readTree(
                envelopeOf("ReviewModerated:" + rejectedId + ":2")).get("payload")
                .get("status").asText());

        long removedId = reviews.insert(new Review(0L, subject, 7301L, 43L, 11L, 3,
                "third review text", true, Review.PENDING_MODERATION, null, 1L,
                "mod-cmd-" + System.nanoTime(), ""));
        assertTrue(reviews.moveStatus(removedId, Review.PENDING_MODERATION, Review.REMOVED,
                1L));
        assertEquals("REMOVED", JSON.readTree(
                envelopeOf("ReviewModerated:" + removedId + ":2")).get("payload")
                .get("status").asText());
    }

    @Test
    void aFailedAnalyticsWriteRollsBackCouponReleaseAndReviewModeration() {
        JdbcCouponStore writer = new JdbcCouponStore(dataSource);
        long templateId = writer.insertTemplate("rollback-" + System.nanoTime(), 200L, 1, 5,
                Instant.parse("2026-01-01T00:00:00Z"), Instant.parse("2027-01-01T00:00:00Z"),
                false);
        long instanceId = writer.insert("rollback-buyer-" + System.nanoTime(), templateId,
                "rollback-claim");
        assertTrue(writer.lock(instanceId, 9401L, "lock-rollback"));
        JdbcCouponStore brokenCoupons = new JdbcCouponStore(dataSource, fact -> {
            throw new IllegalStateException("analytics outbox unavailable");
        });
        assertThrows(IllegalStateException.class,
                () -> brokenCoupons.release(instanceId, 9401L, false));
        assertEquals("LOCKED", jdbc.queryForObject(
                "SELECT status FROM coupon_instance WHERE id = ?", String.class, instanceId));
        assertEquals(9401L, jdbc.queryForObject(
                "SELECT checkout_id FROM coupon_instance WHERE id = ?", Long.class, instanceId));
        assertEquals(0, jdbc.queryForObject(
                "SELECT COUNT(*) FROM coupon_ledger WHERE instance_id = ?"
                        + " AND event IN ('RELEASED', 'EXPIRED')",
                Integer.class, instanceId));

        JdbcReviewStore goodReviews = new JdbcReviewStore(dataSource,
                new JdbcAnalyticsFactOutbox(dataSource));
        long reviewId = goodReviews.insert(new Review(0L,
                "mod-rollback-" + System.nanoTime(), 7302L, 51L, 11L, 5, "rollback text", true,
                Review.PENDING_MODERATION, null, 1L, "mod-rollback-" + System.nanoTime(), ""));
        JdbcReviewStore brokenReviews = new JdbcReviewStore(dataSource, fact -> {
            throw new IllegalStateException("analytics outbox unavailable");
        });
        assertThrows(IllegalStateException.class, () -> brokenReviews.moveStatus(reviewId,
                Review.PENDING_MODERATION, Review.PUBLISHED, 1L));
        Review unchanged = goodReviews.find(reviewId).orElseThrow();
        assertEquals(Review.PENDING_MODERATION, unchanged.status());
        assertEquals(1L, unchanged.version());
        assertEquals(0, count("event_id = ?", "ReviewModerated:" + reviewId + ":2"));
    }

    @Test
    void conversationDraftAndOpenEmitOneFactEachAndReplayWithoutDuplicates() throws Exception {
        Instant at = Instant.parse("2026-12-15T11:00:00Z");
        JdbcMessagingStore messaging = new JdbcMessagingStore(dataSource,
                new JdbcAnalyticsFactOutbox(dataSource), Clock.fixed(at, ZoneOffset.UTC));
        String subject = "msg-buyer-" + System.nanoTime();
        Conversation draft = new Conversation(0L, subject, "ORDER", 8201L, 21L,
                Conversation.DRAFT, List.of(subject), null, null, 1L,
                "msg-cmd-" + System.nanoTime());

        long conversationId = messaging.insert(draft);
        assertEquals(conversationId, messaging.insert(draft));

        String draftEventId = "ConversationDraftCreated:" + conversationId;
        assertEquals(1, count("event_id = ?", draftEventId));
        assertEquals("commerce.messaging.facts.v1", jdbc.queryForObject(
                "SELECT topic FROM analytics_outbox WHERE event_id = ?", String.class,
                draftEventId));
        assertEquals(Long.toString(conversationId), jdbc.queryForObject(
                "SELECT partition_key FROM analytics_outbox WHERE event_id = ?", String.class,
                draftEventId));
        JsonNode draftEnvelope = JSON.readTree(envelopeOf(draftEventId));
        assertEquals("commerce/messaging", draftEnvelope.get("domain_owner").asText());
        assertEquals("ConversationDraftCreated", draftEnvelope.get("type").asText());
        assertEquals("conversation:" + conversationId + ":draft",
                draftEnvelope.get("idempotency_key").asText());
        assertEquals("2026-12-15T11:00:00Z", draftEnvelope.get("occurred_at").asText());
        assertEquals(subject, draftEnvelope.get("context").get("subject_id").asText());
        JsonNode draftPayload = draftEnvelope.get("payload");
        assertEquals(Long.toString(conversationId), draftPayload.get("conversation_id").asText());
        assertEquals("21", draftPayload.get("shop_id").asText());

        assertTrue(messaging.open(conversationId, List.of(subject, "merchant-" + conversationId), 1L));
        assertFalse(messaging.open(conversationId, List.of(subject, "merchant-" + conversationId), 1L));

        String initiatedEventId = "ConversationInitiated:" + conversationId;
        assertEquals(1, count("event_id = ?", initiatedEventId));
        String initiatedJson = envelopeOf(initiatedEventId);
        JsonNode initiatedEnvelope = JSON.readTree(initiatedJson);
        assertEquals("commerce/messaging", initiatedEnvelope.get("domain_owner").asText());
        assertEquals("ConversationInitiated", initiatedEnvelope.get("type").asText());
        assertEquals("conversation:" + conversationId + ":initiated",
                initiatedEnvelope.get("idempotency_key").asText());
        assertEquals("2", initiatedEnvelope.get("aggregate_version").asText());
        assertEquals("2026-12-15T11:00:00Z", initiatedEnvelope.get("occurred_at").asText());
        assertEquals(subject, initiatedEnvelope.get("context").get("subject_id").asText());
        JsonNode initiatedPayload = initiatedEnvelope.get("payload");
        assertEquals(Long.toString(conversationId),
                initiatedPayload.get("conversation_id").asText());
        assertEquals(subject, initiatedPayload.get("buyer_subject_id").asText());
        assertEquals("21", initiatedPayload.get("shop_id").asText());
        assertFalse(initiatedJson.contains("merchant-" + conversationId));
    }

    @Test
    void aConversationFactFailureRollsBackTheDraftAndOpen() {
        JdbcMessagingStore good = new JdbcMessagingStore(dataSource,
                new JdbcAnalyticsFactOutbox(dataSource));
        JdbcMessagingStore broken = new JdbcMessagingStore(dataSource, fact -> {
            throw new IllegalStateException("analytics outbox unavailable");
        });
        String subject = "msg-rollback-" + System.nanoTime();
        Conversation draft = new Conversation(0L, subject, "ORDER", 8202L, 21L,
                Conversation.DRAFT, List.of(subject), null, null, 1L,
                "msg-rollback-cmd-" + System.nanoTime());

        assertThrows(IllegalStateException.class, () -> broken.insert(draft));
        assertTrue(good.findDraftKey(subject, "ORDER", 8202L, draft.commandKey()).isEmpty());

        long conversationId = good.insert(draft);
        assertThrows(IllegalStateException.class, () -> broken.open(conversationId,
                List.of(subject, "merchant-" + conversationId), 1L));
        Conversation afterFailedOpen = good.find(conversationId).orElseThrow();
        assertEquals(Conversation.DRAFT, afterFailedOpen.status());
        assertEquals(1L, afterFailedOpen.version());
        assertEquals(List.of(subject), afterFailedOpen.participants());
        assertEquals(0, count("event_id = ?", "ConversationInitiated:" + conversationId));
    }

    private static List<String> envelopes(String type) {
        return jdbc.query("SELECT envelope_json FROM analytics_outbox WHERE event_type = ?"
                        + " ORDER BY created_at, event_id",
                (rs, rowNum) -> rs.getString(1), type);
    }

    private static String envelopeOf(String eventId) {
        return jdbc.queryForObject(
                "SELECT envelope_json FROM analytics_outbox WHERE event_id = ?", String.class,
                eventId);
    }

    private static int count(String where, Object... args) {
        Integer total = jdbc.queryForObject(
                "SELECT COUNT(*) FROM analytics_outbox WHERE " + where, Integer.class, args);
        return total == null ? 0 : total;
    }

    private static void apply(String migration) throws Exception {
        String sql;
        try (InputStream in = AnalyticsOutboxPersistenceTest.class.getClassLoader()
                .getResourceAsStream(migration)) {
            if (in == null) {
                throw new IllegalStateException(migration + " missing");
            }
            sql = new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String part : split(sql)) {
                statement.execute(part);
            }
        }
    }

    private static List<String> split(String sql) {
        List<String> statements = new ArrayList<>();
        StringBuilder current = new StringBuilder();
        boolean inString = false;
        boolean inLineComment = false;
        for (int i = 0; i < sql.length(); i++) {
            char c = sql.charAt(i);
            if (inLineComment) {
                if (c == '\n') {
                    inLineComment = false;
                    current.append(c);
                }
                continue;
            }
            if (!inString && c == '-' && i + 1 < sql.length() && sql.charAt(i + 1) == '-') {
                inLineComment = true;
                i++;
                continue;
            }
            if (c == '\'') {
                if (inString && i + 1 < sql.length() && sql.charAt(i + 1) == '\'') {
                    current.append("''");
                    i++;
                    continue;
                }
                inString = !inString;
            }
            if (c == ';' && !inString) {
                if (!current.toString().isBlank()) {
                    statements.add(current.toString());
                }
                current.setLength(0);
                continue;
            }
            current.append(c);
        }
        if (!current.toString().isBlank()) {
            statements.add(current.toString());
        }
        return statements;
    }
}
