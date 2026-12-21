package com.frostloom.market.review;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.governance.JdbcReportStore;
import com.frostloom.market.governance.Report;
import com.frostloom.market.governance.ReportService;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import com.frostloom.market.merchant.ShopMembershipRepository;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.messaging.Conversation;
import com.frostloom.market.messaging.DurableMessage;
import com.frostloom.market.messaging.DurableMessageService;
import com.frostloom.market.messaging.JdbcMessagingStore;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Reviews, messaging and governance against a real MySQL.
 *
 * <p>The service-level rules are tested in memory; this class proves the
 * authority. The one-review-per-line key is what stops a second review, the
 * message's sequence is allocated under a row lock, the evidence reference is
 * written once, and a stale moderation version matches no row.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class ReviewPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcReviewStore reviews;
    private static JdbcMessagingStore messaging;
    private static JdbcReportStore governance;
    private static ReviewEntitlementService reviewService;
    private static DurableMessageService chat;
    private static ReportService reports;

    private static final long ORDER = 7101L;
    private static final long SHOP = 10L;
    private static final String BUYER = "buyer-1";
    private static final String OWNER = "owner-1";
    private static final String OPERATOR = "operator-1";

    @BeforeAll
    static void setUp() throws Exception {
        apply("db/migration/V1__account_merchant.sql");
        apply("db/migration/V2__catalog_pricing.sql");
        apply("db/migration/V3__coupons_welfare.sql");
        apply("db/migration/V4__review_messaging_governance.sql");
        apply("db/migration/V12__review_images.sql");
        reviews = new JdbcReviewStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        messaging = new JdbcMessagingStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        governance = new JdbcReportStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());

        PurchasedLinePort purchases = (orderId, lineId) ->
                orderId == ORDER
                        ? Optional.of(new PurchasedLine(ORDER, lineId, BUYER, SHOP, 1, 0, true))
                        : Optional.empty();
        ShopMembershipRepository memberships = new ShopMembershipRepository() {
            @Override
            public Optional<ShopMembership> find(String subjectId, long shopId) {
                return subjectId.equals(OWNER) && shopId == SHOP
                        ? Optional.of(new ShopMembership(OWNER, SHOP, "OWNER"))
                        : Optional.empty();
            }
        };
        reviewService = new ReviewEntitlementService(reviews, purchases,
                new ShopMembershipService(memberships), governance);
        chat = new DurableMessageService(messaging, messaging,
                (message, participants) -> { },
                (conversationId, ref) -> ref.startsWith("att:" + conversationId + ":"),
                shopId -> List.of(OWNER), messaging, governance,
                new com.frostloom.market.messaging.ConversationContextPort() {
                    @Override
                    public Optional<com.frostloom.market.messaging.ConversationContextPort.OrderContext>
                            order(long orderId) {
                        // Every order the messaging tests name is the buyer's
                        // own at this shop; the context port's rules are
                        // pinned in ReviewEntitlementTest.
                        return Optional.of(new com.frostloom.market.messaging
                                .ConversationContextPort.OrderContext(BUYER, SHOP));
                    }

                    @Override
                    public Optional<Long> shopOfProduct(long productId) {
                        return Optional.empty();
                    }

                    @Override
                    public Optional<com.frostloom.market.messaging.ConversationContextPort.OrderContext>
                            afterSale(long afterSaleId) {
                        return Optional.empty();
                    }
                });
        reports = new ReportService(governance, new com.frostloom.market.governance.EvidenceStore() {
            @Override
            public String snapshot(String type, long id, long version) {
                return "evidence:" + type + ":" + id + ":v" + version;
            }

            @Override
            public long shopIdFor(String type, long id) {
                return SHOP;
            }
        }, memberships, governance);
    }

    @AfterAll
    static void tearDown() {
        reviews.close();
        messaging.close();
        governance.close();
    }

    /**
     * Fails if the one-review-per-line key is missing. A second insert on the
     * same line must be refused by the database, not by a service that might
     * be bypassed.
     */
    @Test
    void theDatabaseRefusesASecondReviewOnOneLine() {
        long line = 71011L;
        long reviewId = reviewService.submit(BUYER, ORDER, line, "cmd-1", new ReviewContent(1, "破损了"));

        assertThrows(IllegalStateException.class, () -> reviews.insert(new Review(0L, BUYER, ORDER,
                line, SHOP, 5, "第二次", true, Review.PENDING_MODERATION, null, 1L, "cmd-2",
                "")));
        assertEquals(1, count("review", "line_id = " + line));
        assertTrue(reviews.find(reviewId).isPresent());
    }

    /**
     * Fails if a stale moderation version is accepted. The conditional update
     * matches no row, and the service reports the lost race.
     */
    @Test
    void aStaleModerationVersionIsRefused() {
        long line = 71012L;
        reviewService.submit(BUYER, ORDER, line, "cmd-1", new ReviewContent(1, "破损了"));

        assertThrows(OptimisticLockException.class,
                () -> reviewService.reject(reviews.findByLine(ORDER, line).orElseThrow().id(),
                        new Actor(OPERATOR, true), "违规", 99L));
    }

    /**
     * Fails if the merchant reply overwrites the buyer's text. The reply is a
     * separate column and the review's own content is unchanged.
     */
    @Test
    void aMerchantReplyLeavesTheBuyersContentIntact() {
        long line = 71013L;
        reviewService.submit(BUYER, ORDER, line, "cmd-1", new ReviewContent(1, "破损了"));
        long reviewId = reviews.findByLine(ORDER, line).orElseThrow().id();
        reviewService.publish(reviewId, new Actor(OPERATOR, true), 1L);

        reviewService.replyAsMerchant(reviewId, new Actor(OWNER, false), "已补发", 2L);

        Review stored = reviews.find(reviewId).orElseThrow();
        assertEquals("破损了", stored.text());
        assertEquals(1, stored.rating());
        assertEquals("已补发", stored.merchantReply());
        assertEquals(List.of("review.publish", "review.reply"),
                governance.entriesFor("review", reviewId).stream().map(e -> e.action()).toList());
    }

    /**
     * Fails if a merchant can hide a review. The platform flag is what gates
     * it, and a shop membership does not carry that flag.
     */
    @Test
    void aMerchantCannotHideAReview() {
        long line = 71014L;
        reviewService.submit(BUYER, ORDER, line, "cmd-1", new ReviewContent(1, "破损了"));
        long reviewId = reviews.findByLine(ORDER, line).orElseThrow().id();
        reviewService.publish(reviewId, new Actor(OPERATOR, true), 1L);

        assertThrows(ForbiddenException.class,
                () -> reviewService.hide(reviewId, new Actor(OWNER, false), "差评", 2L));
        assertEquals(Review.PUBLISHED, reviews.find(reviewId).orElseThrow().status());
    }

    /**
     * Fails if a retried send stores a second message. The client message id
     * is the unique key, and the retry returns the stored row.
     */
    @Test
    void aRetriedSendStoresOneMessage() {
        long conversationId = chat.createDraft(BUYER, "ORDER", 7201L, SHOP, "draft-1");
        chat.open(conversationId, BUYER, 1L);

        DurableMessage first = chat.send(conversationId, BUYER, "m-1", "在吗", List.of());
        DurableMessage replay = chat.send(conversationId, BUYER, "m-1", "在吗", List.of());

        assertEquals(first.id(), replay.id());
        assertEquals(first.createdAt(), replay.createdAt());
        assertTrue(first.createdAt() != null && !first.createdAt().isBlank(),
                "persisted messages carry createdAt");
        assertEquals(1, chat.history(conversationId, OWNER, 0, 50).size());
    }

    /**
     * Fails if message sequences are not allocated under the conversation's
     * lock. Concurrent sends must get distinct, ordered sequences.
     */
    @Test
    void concurrentSendsGetDistinctSequences() throws Exception {
        long conversationId = chat.createDraft(BUYER, "ORDER", 7301L, SHOP, "draft-1");
        chat.open(conversationId, BUYER, 1L);
        int sends = 8;
        List<Thread> threads = new ArrayList<>();
        for (int i = 0; i < sends; i++) {
            String clientId = "m-" + i;
            threads.add(new Thread(() -> chat.send(conversationId, BUYER, clientId, "hi", List.of())));
        }
        threads.forEach(Thread::start);
        for (Thread thread : threads) {
            thread.join(30_000);
        }

        List<DurableMessage> history = chat.history(conversationId, OWNER, 0, 50);
        assertEquals(sends, history.size());
        assertEquals(sends, history.stream().map(DurableMessage::sequence).distinct().count());
        for (int i = 0; i < sends; i++) {
            assertEquals(i + 1, history.get(i).sequence(), "sequences are consecutive");
        }
    }

    /**
     * Fails if the participant snapshot is not durable. A participant added at
     * open can read history; a non-participant cannot.
     */
    @Test
    void theParticipantSnapshotIsDurable() {
        long conversationId = chat.createDraft(BUYER, "ORDER", 7401L, SHOP, "draft-1");
        chat.open(conversationId, BUYER, 1L);

        Conversation opened = messaging.find(conversationId).orElseThrow();
        assertEquals(List.of(BUYER, OWNER), opened.participants());
        assertThrows(ForbiddenException.class,
                () -> chat.history(conversationId, "stranger-1", 0, 50));
    }

    /**
     * Fails if "my conversations" is not scoped to the participant snapshot, or
     * if a draft is missing from it. The listing is what a page renders; a
     * query that returned every conversation would leak other buyers' threads,
     * and one that skipped drafts would leave the initiator unable to find the
     * thread they must open.
     */
    @Test
    void myConversationsComeFromTheParticipantSnapshot() {
        long active = chat.createDraft(BUYER, "ORDER", 7601L, SHOP, "draft-a");
        chat.open(active, BUYER, 1L);
        long draft = chat.createDraft(BUYER, "ORDER", 7602L, SHOP, "draft-b");
        // Another buyer's thread, inserted through the store: the service's
        // context check would refuse a draft about an order the fixture's port
        // already attributes to this buyer, and the listing's scoping is what
        // this test is about, not the context rules.
        long other = messaging.insert(new Conversation(0L, "buyer-2", "ORDER", 7603L, SHOP,
                Conversation.DRAFT, List.of("buyer-2"), null, null, 1L, "draft-c"));

        List<Long> buyer = chat.myConversations(BUYER).stream()
                .map(Conversation::id).toList();
        List<Long> owner = chat.myConversations(OWNER).stream()
                .map(Conversation::id).toList();

        // The container is shared with the other messaging tests, so the buyer
        // has their conversations too; what this pins is that both of this
        // test's threads are listed, newest first, and that the other buyer's
        // is not.
        assertTrue(buyer.contains(draft) && buyer.contains(active));
        assertTrue(buyer.indexOf(draft) < buyer.indexOf(active), "newest first");
        assertTrue(owner.contains(active), "the owner was snapshotted at open");
        assertTrue(!owner.contains(draft), "an unopened draft has only its initiator");
        assertTrue(chat.myConversations("stranger-1").isEmpty());
        assertTrue(!buyer.contains(other), "another buyer's thread is not listed");
    }

    /**
     * Fails if a read cursor is shared between participants. Each participant's
     * cursor is its own row, and a lower value never overwrites a higher one.
     */
    @Test
    void readCursorsArePerParticipant() {
        long conversationId = chat.createDraft(BUYER, "ORDER", 7501L, SHOP, "draft-1");
        chat.open(conversationId, BUYER, 1L);
        DurableMessage message = chat.send(conversationId, BUYER, "m-1", "在吗", List.of());

        chat.markRead(conversationId, OWNER, message.sequence());
        chat.markRead(conversationId, OWNER, 0);

        assertEquals(message.sequence(),
                messaging.find(conversationId, OWNER).orElseThrow().lastReadSequence());
        assertTrue(messaging.find(conversationId, BUYER).isEmpty());
    }

    /**
     * Fails if the evidence reference is rewritten after submit. The stored
     * reference names the version the reporter saw.
     */
    @Test
    void theEvidenceReferenceIsWrittenOnce() {
        long reportId = reports.submit("stranger-1", "REVIEW", 7601L, SHOP, "辱骂", 2, "cmd-1");

        assertEquals("evidence:REVIEW:7601:v2", governance.find(reportId).orElseThrow().evidenceRef());
        assertEquals("submitted", governance.find(reportId).orElseThrow().status());
    }

    /**
     * Fails if a merchant who is also a platform operator may adjudicate a
     * report against their own shop. The membership check is what excludes them.
     */
    @Test
    void anOperatorWhoOwnsTheShopCannotAdjudicate() {
        long reportId = reports.submit("stranger-1", "REVIEW", 7701L, SHOP, "辱骂", 1, "cmd-1");

        assertThrows(ForbiddenException.class,
                () -> reports.claimForReview(reportId, new Actor(OWNER, true)));
        assertEquals("submitted", governance.find(reportId).orElseThrow().status());
    }

    /**
     * Fails if the report state machine is not conditional. A command from the
     * wrong state matches no row, and the audit trail records only what ran.
     */
    @Test
    void theReportStateMachineIsConditional() {
        long reportId = reports.submit("stranger-1", "REVIEW", 7801L, SHOP, "辱骂", 1, "cmd-1");
        reports.claimForReview(reportId, new Actor(OPERATOR, true));
        reports.action(reportId, new Actor(OPERATOR, true), "隐藏");

        assertThrows(IllegalStateException.class,
                () -> reports.action(reportId, new Actor(OPERATOR, true), "重复处置"));
        assertEquals(Report.ACTIONED, governance.find(reportId).orElseThrow().status());
        assertEquals(List.of("report.submit", "report.claim", "report.action"),
                governance.entriesFor("report", reportId).stream().map(e -> e.action()).toList());
    }

    // ---- helpers ----

    private static int count(String table, String where) {
        Integer count = new org.springframework.jdbc.core.JdbcTemplate(
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword()))
                .queryForObject("SELECT COUNT(*) FROM " + table + " WHERE " + where, Integer.class);
        return count == null ? 0 : count;
    }

    private static void apply(String resource) throws IOException, SQLException {
        String sql;
        try (InputStream in = ReviewPersistenceTest.class.getClassLoader().getResourceAsStream(resource)) {
            assertTrue(in != null, resource + " must be on the test classpath");
            sql = new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String part : splitStatements(sql)) {
                statement.execute(part);
            }
        }
    }

    /** Splits on {@code ;} without breaking on one inside a literal or comment. */
    static List<String> splitStatements(String sql) {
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
