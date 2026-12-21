package com.frostloom.market.review;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.governance.EvidenceStore;
import com.frostloom.market.governance.InMemoryAuditTrail;
import com.frostloom.market.governance.Report;
import com.frostloom.market.governance.ReportRepository;
import com.frostloom.market.governance.ReportService;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import com.frostloom.market.merchant.ShopMembershipRepository;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.messaging.AttachmentScope;
import com.frostloom.market.messaging.Conversation;
import com.frostloom.market.messaging.ConversationContextPort;
import com.frostloom.market.messaging.ConversationRepository;
import com.frostloom.market.messaging.DurableMessage;
import com.frostloom.market.messaging.DurableMessageService;
import com.frostloom.market.messaging.MessageRepository;
import com.frostloom.market.messaging.ReadCursor;
import com.frostloom.market.messaging.ReadCursorRepository;
import com.frostloom.market.messaging.RealtimeDelivery;
import com.frostloom.market.messaging.ShopContactDirectory;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import org.junit.jupiter.api.Test;

/**
 * Reviews, buyer/merchant messaging and reports: the three places where a
 * verified relationship is the only thing that may grant access.
 *
 * <p><b>Review.</b> The verified-purchase badge is a server fact, not a field
 * the caller sends. A review belongs to a delivered order line, one review per
 * line, and the shop that sold the line may reply but may not delete, hide or
 * otherwise erase a negative review: moderation belongs to the platform, and
 * every moderation decision is audited.
 *
 * <p><b>Messaging.</b> MySQL holds the message and the read permission; the
 * socket only carries a copy of what is already stored. A repeated client
 * message id returns the stored message instead of sending twice, an offline
 * recipient reads the same history, and a workspace id is a billing mapping —
 * it grants nothing here.
 *
 * <p><b>Reports.</b> The evidence is an immutable reference captured at submit
 * time, the state machine is submitted → in_review → actioned/rejected →
 * appealed → closed, and neither the reporter nor a merchant of the reported
 * shop may adjudicate it.
 *
 * <p>Each test names the production change that would make it fail.
 */
class ReviewEntitlementTest {

    private static final long ORDER = 7001L;
    private static final long LINE = 70011L;
    private static final long PRODUCT = 70021L;
    private static final long SHOP = 10L;
    private static final String BUYER = "buyer-1";
    private static final String STRANGER = "stranger-1";
    private static final String OWNER = "owner-1";
    private static final String OPERATOR = "operator-1";

    private final InMemoryReviews reviews = new InMemoryReviews();
    private final InMemoryPurchases purchases = new InMemoryPurchases();
    private final InMemoryMemberships memberships = new InMemoryMemberships();
    private final InMemoryAuditTrail audit = new InMemoryAuditTrail();

    /** A delivered line bought by {@link #BUYER} with {@code quantity} units. */
    private static PurchasedLine delivered(int quantity) {
        return new PurchasedLine(ORDER, LINE, BUYER, SHOP, quantity, 0, true);
    }
    private final ReviewEntitlementService service = new ReviewEntitlementService(
            reviews, purchases, new ShopMembershipService(memberships), audit);

    // ---- review: entitlement ----

    /**
     * The bound Review Focus case: the shop that received a one-star review may
     * not delete it.
     *
     * <p>Hiding and removing are moderation commands. A merchant holding the
     * shop's owner role is not a platform operator, and letting the seller
     * erase criticism makes every rating on the site meaningless.
     */
    @Test
    void merchantCannotDeleteNegativeReview() {
        purchases.put(delivered(1));
        memberships.put(OWNER, SHOP, "OWNER");
        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(1, "破损了"));
        service.publish(reviewId, new Actor(OPERATOR, true), 1L);

        assertThrows(ForbiddenException.class,
                () -> service.hide(reviewId, new Actor(OWNER, false), "差评影响生意", 2L));
        assertThrows(ForbiddenException.class,
                () -> service.remove(reviewId, new Actor(OWNER, false), 2L));

        assertEquals("PUBLISHED", reviews.find(reviewId).orElseThrow().status());
        assertEquals(List.of("review.publish"), audit.actionsFor("review", reviewId),
                "the refused moderation commands wrote no audit entry");
    }

    /**
     * Fails if a review is accepted for a line the buyer never bought. The
     * purchase fact is the entitlement; without it anyone can review anything.
     */
    @Test
    void anUnpurchasedLineCannotBeReviewed() {
        assertThrows(IllegalStateException.class,
                () -> service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(5, "很好")));

        assertEquals(0, reviews.count());
    }

    /**
     * Fails if a paid-but-undelivered line is reviewable. The entitlement is
     * keyed by a <em>delivered</em> line, not merely a paid one.
     */
    @Test
    void anUndeliveredLineCannotBeReviewed() {
        purchases.put(new PurchasedLine(ORDER, LINE, BUYER, SHOP, 1, 0, false));

        assertThrows(IllegalStateException.class,
                () -> service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(5, "很好")));
    }

    /**
     * Fails if one buyer may review another buyer's line. The line's buyer is
     * the fact; the subject in the token must match it.
     */
    @Test
    void aReviewerCannotReviewAnotherBuyersLine() {
        purchases.put(new PurchasedLine(ORDER, LINE, BUYER, SHOP, 1, 0, true));

        assertThrows(ForbiddenException.class,
                () -> service.submit(STRANGER, ORDER, LINE, "cmd-1", new ReviewContent(5, "很好")));
    }

    /**
     * Fails if the verified badge comes from the request. The buyer sends a
     * rating and text; the badge is derived from the delivered line the server
     * looked up.
     */
    @Test
    void aDeliveredLineGetsTheVerifiedBadgeFromTheFact() {
        purchases.put(new PurchasedLine(ORDER, LINE, BUYER, SHOP, 1, 0, true));

        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(5, "很好"));

        Review stored = reviews.find(reviewId).orElseThrow();
        assertTrue(stored.verifiedPurchase(), "the delivered line is the badge");
        assertEquals("PENDING_MODERATION", stored.status());
    }

    /**
     * Fails if a retried submit creates a second review. The command key
     * returns the original; a different key on the same line is refused, because
     * one line has one review.
     */
    @Test
    void aDuplicateReviewIsRefused() {
        purchases.put(new PurchasedLine(ORDER, LINE, BUYER, SHOP, 1, 0, true));

        long first = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(5, "很好"));
        long replay = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(5, "很好"));
        assertEquals(first, replay, "the retried command returns the original review");

        assertThrows(IllegalStateException.class,
                () -> service.submit(BUYER, ORDER, LINE, "cmd-2", new ReviewContent(1, "改主意了")));
        assertEquals(1, reviews.count());
    }

    /**
     * Fails if a line already fully refunded at submit time still gets the
     * badge. The badge is derived from the purchase fact, not assumed.
     */
    @Test
    void aLineFullyRefundedBeforeSubmissionGetsNoBadge() {
        purchases.put(new PurchasedLine(ORDER, LINE, BUYER, SHOP, 1, 1, true));

        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(2, "一般"));

        assertFalse(reviews.find(reviewId).orElseThrow().verifiedPurchase());
    }

    /**
     * Fails if a full refund leaves the verified badge in place. A fully
     * refunded line is no longer a completed purchase, so the badge is
     * withdrawn — the review stays published, because a refund is not a
     * moderation decision.
     */
    @Test
    void aFullyRefundedLineLosesTheVerifiedBadge() {
        purchases.put(new PurchasedLine(ORDER, LINE, BUYER, SHOP, 2, 0, true));
        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(2, "一般"));

        service.applyRefundFact(ORDER, LINE, 2);

        assertFalse(reviews.find(reviewId).orElseThrow().verifiedPurchase());
        assertEquals("PENDING_MODERATION", reviews.find(reviewId).orElseThrow().status(),
                "a refund does not moderate the review");
    }

    /**
     * Fails if any refund withdraws the badge. A partial refund still leaves a
     * delivered purchase behind.
     */
    @Test
    void aPartialRefundKeepsTheVerifiedBadge() {
        purchases.put(new PurchasedLine(ORDER, LINE, BUYER, SHOP, 2, 0, true));
        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(2, "一般"));

        service.applyRefundFact(ORDER, LINE, 1);

        assertTrue(reviews.find(reviewId).orElseThrow().verifiedPurchase());
    }

    // ---- review: moderation and replies ----

    /**
     * Fails if a merchant reply rewrites the buyer's rating or text. A reply is
     * an addition; the review's own content is immutable.
     */
    @Test
    void merchantReplyDoesNotChangeTheBuyersContentOrRating() {
        purchases.put(delivered(1));
        memberships.put(OWNER, SHOP, "OWNER");
        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(1, "破损了"));
        service.publish(reviewId, new Actor(OPERATOR, true), 1L);

        service.replyAsMerchant(reviewId, new Actor(OWNER, false), "已补发，抱歉", 2L);

        Review stored = reviews.find(reviewId).orElseThrow();
        assertEquals(1, stored.rating());
        assertEquals("破损了", stored.text());
        assertEquals("已补发，抱歉", stored.merchantReply());
        assertEquals("PUBLISHED", stored.status());
        assertEquals(List.of("review.publish", "review.reply"), audit.actionsFor("review", reviewId));
    }

    /**
     * Fails if a member of one shop may reply to another shop's review. The
     * membership is checked against the review's shop, not against any shop.
     */
    @Test
    void aMerchantCannotReplyForAnotherShop() {
        purchases.put(delivered(1));
        memberships.put(OWNER, 20L, "OWNER");
        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(1, "破损了"));
        service.publish(reviewId, new Actor(OPERATOR, true), 1L);

        assertThrows(ForbiddenException.class,
                () -> service.replyAsMerchant(reviewId, new Actor(OWNER, false), "不是我店", 2L));
    }

    /**
     * Fails if a stale moderation command is applied. A reviewer acting on a
     * version the row has already left must lose, not overwrite a newer state.
     */
    @Test
    void aStaleModerationCommandIsRefused() {
        purchases.put(delivered(1));
        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(1, "破损了"));

        // The reviewer read version 99; the row never left version 1.
        assertThrows(OptimisticLockException.class,
                () -> service.reject(reviewId, new Actor(OPERATOR, true), "违规", 99L));
        assertEquals("PENDING_MODERATION", reviews.find(reviewId).orElseThrow().status());
    }

    /**
     * Fails if a customer may hide a review. Only the platform moderates
     * published content; the review's author may withdraw it, which is a
     * different command with a different outcome.
     */
    @Test
    void aNonOperatorCannotHideAReview() {
        purchases.put(delivered(1));
        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(1, "破损了"));
        service.publish(reviewId, new Actor(OPERATOR, true), 1L);

        assertThrows(ForbiddenException.class,
                () -> service.hide(reviewId, new Actor(STRANGER, false), "不喜欢", 2L));
    }

    /**
     * Fails if anyone but the author or the platform may remove a review. The
     * author's withdrawal is allowed; a stranger's is not.
     */
    @Test
    void theAuthorMayRemoveTheirOwnReview() {
        purchases.put(delivered(1));
        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(1, "破损了"));

        assertThrows(ForbiddenException.class,
                () -> service.remove(reviewId, new Actor(STRANGER, false), 1L));

        service.remove(reviewId, new Actor(BUYER, false), 1L);
        assertEquals("REMOVED", reviews.find(reviewId).orElseThrow().status());
    }

    /**
     * Fails if a rejected review can be published by a late approval. REJECTED
     * is terminal; a new submission is a new intent.
     */
    @Test
    void aRejectedReviewCannotBePublished() {
        purchases.put(delivered(1));
        long reviewId = service.submit(BUYER, ORDER, LINE, "cmd-1", new ReviewContent(1, "破损了"));
        service.reject(reviewId, new Actor(OPERATOR, true), "广告", 1L);

        assertThrows(IllegalStateException.class,
                () -> service.publish(reviewId, new Actor(OPERATOR, true), 2L));
        assertEquals("REJECTED", reviews.find(reviewId).orElseThrow().status());
    }

    // ---- messaging ----

    private final InMemoryConversations conversations = new InMemoryConversations();
    private final InMemoryMessages messages = new InMemoryMessages();
    private final RecordingDelivery delivery = new RecordingDelivery();
    private final InMemoryAttachments attachments = new InMemoryAttachments();
    private final InMemoryContacts contacts = new InMemoryContacts();
    private final InMemoryContexts contexts = new InMemoryContexts();
    private final InMemoryCursors cursors = new InMemoryCursors();
    private final DurableMessageService chat = new DurableMessageService(conversations, messages,
            delivery, attachments, contacts, cursors, audit, contexts);

    private long activeConversation() {
        contacts.put(SHOP, List.of(OWNER));
        contexts.order(ORDER, BUYER, SHOP);
        long id = chat.createDraft(BUYER, "ORDER", ORDER, SHOP, "draft-1");
        chat.open(id, BUYER, 1L);
        return id;
    }

    /**
     * Fails if a stranger can read or write a conversation they are not in.
     * Participation is the read permission, and the socket is not a second
     * authority for it.
     */
    @Test
    void aNonParticipantCannotReadOrSend() {
        long conversationId = activeConversation();

        assertThrows(ForbiddenException.class,
                () -> chat.history(conversationId, STRANGER, 0, 50));
        assertThrows(ForbiddenException.class,
                () -> chat.send(conversationId, STRANGER, "m-1", "在吗", List.of()));
        assertEquals(0, messages.count());
    }

    /**
     * Fails if a workspace id is treated as a chat permission. The AI tenant's
     * workspace mapping is a billing relationship; the subject still has to be
     * a participant here.
     */
    @Test
    void aWorkspaceIdIsNotChatPermission() {
        long conversationId = activeConversation();
        conversations.markWorkspace(conversationId, "ws-1");

        assertThrows(ForbiddenException.class,
                () -> chat.send(conversationId, "workspace-colleague", "m-1", "在吗", List.of()));

        chat.send(conversationId, BUYER, "m-2", "在吗", List.of());
        assertEquals(1, messages.count(), "the participant's message is the only one stored");
    }

    /**
     * Fails if a blocked conversation still accepts messages. Blocking is a
     * participant's safety control, so new sends are refused while the stored
     * history stays readable.
     */
    @Test
    void aBlockedConversationRefusesNewMessages() {
        long conversationId = activeConversation();
        chat.send(conversationId, BUYER, "m-1", "在吗", List.of());

        chat.block(conversationId, BUYER, "骚扰");

        assertThrows(IllegalStateException.class,
                () -> chat.send(conversationId, OWNER, "m-2", "在的", List.of()));
        assertEquals(1, chat.history(conversationId, OWNER, 0, 50).size());
    }

    /**
     * Fails if anyone may unblock. The block belongs to the participant who
     * set it; another participant lifting it would override their decision.
     */
    @Test
    void onlyTheBlockerCanUnblock() {
        long conversationId = activeConversation();
        chat.block(conversationId, BUYER, "骚扰");

        assertThrows(ForbiddenException.class, () -> chat.unblock(conversationId, OWNER));

        chat.unblock(conversationId, BUYER);
        chat.send(conversationId, OWNER, "m-1", "在的", List.of());
        assertEquals(1, messages.count());
    }

    /**
     * Fails if a retried send stores a second message. The client message id is
     * the deduplicator; the retry returns the stored message and delivers it no
     * second time.
     */
    @Test
    void aRepeatedClientMessageIdReturnsTheStoredMessage() {
        long conversationId = activeConversation();

        DurableMessage first = chat.send(conversationId, BUYER, "m-1", "在吗", List.of());
        DurableMessage replay = chat.send(conversationId, BUYER, "m-1", "在吗", List.of());

        assertEquals(first.id(), replay.id());
        assertEquals(1, messages.count());
        assertEquals(1, delivery.delivered.size(), "the retry is not delivered again");
    }

    /**
     * Fails if the socket write happens before the durable one. When the store
     * refuses, nothing may have been pushed — a message a recipient saw but the
     * database never kept is a message that never existed.
     */
    @Test
    void aMessageIsStoredBeforeItIsDelivered() {
        long conversationId = activeConversation();
        messages.failNextAppend = true;

        assertThrows(RuntimeException.class,
                () -> chat.send(conversationId, BUYER, "m-1", "在吗", List.of()));

        assertTrue(delivery.delivered.isEmpty(), "nothing may be delivered for an unstored message");
    }

    /**
     * Fails if a failed socket write loses the message. The store is the
     * authority, so the message is in history even though delivery threw.
     */
    @Test
    void aFailedRealtimeDeliveryDoesNotLoseTheMessage() {
        long conversationId = activeConversation();
        delivery.failNext = true;

        chat.send(conversationId, BUYER, "m-1", "在吗", List.of());

        assertEquals(1, chat.history(conversationId, BUYER, 0, 50).size());
    }

    /**
     * Fails if history is served from the socket. The recipient was never
     * connected; the durable rows are the only source, ordered by sequence, and
     * the cursor returns only what comes after it.
     */
    @Test
    void offlineHistoryIsServedFromTheDurableStore() {
        long conversationId = activeConversation();
        chat.send(conversationId, BUYER, "m-1", "第一条", List.of());
        chat.send(conversationId, BUYER, "m-2", "第二条", List.of());

        List<DurableMessage> all = chat.history(conversationId, OWNER, 0, 50);
        List<DurableMessage> afterFirst = chat.history(conversationId, OWNER, all.get(0).sequence(), 50);

        assertEquals(List.of("第一条", "第二条"), all.stream().map(DurableMessage::body).toList());
        assertEquals(List.of("第二条"), afterFirst.stream().map(DurableMessage::body).toList());
    }

    /**
     * Fails if an attachment reference outside the conversation's authorized
     * scope is accepted. An attachment is a reference into an authorized store,
     * not a URL the sender can point anywhere.
     */
    @Test
    void anAttachmentOutsideTheConversationScopeIsRefused() {
        long conversationId = activeConversation();

        assertThrows(IllegalStateException.class,
                () -> chat.send(conversationId, BUYER, "m-1", "看这个", List.of("att:99:file")));

        assertEquals(0, messages.count());
        assertTrue(delivery.delivered.isEmpty());
    }

    /**
     * Fails if a closed conversation can be reopened. CLOSED is terminal; a new
     * contact is a new conversation, so the old one cannot come back with its
     * retention clock reset.
     */
    @Test
    void aClosedConversationCannotBeReopened() {
        long conversationId = activeConversation();
        chat.close(conversationId, BUYER);

        assertThrows(IllegalStateException.class, () -> chat.open(conversationId, BUYER, 2L));
        assertEquals("CLOSED", conversations.find(conversationId).orElseThrow().status());
    }

    /**
     * Fails if "my conversations" lists a thread the caller is not in, or if a
     * draft is missing from it. Participation is the permission; the initiator
     * is a draft's only participant and must be able to find it to open it.
     */
    @Test
    void myConversationsAreTheSubjectsParticipants() {
        long conversationId = activeConversation();
        contexts.product(PRODUCT, SHOP);
        long draft = chat.createDraft(BUYER, "PRODUCT", PRODUCT, SHOP, "draft-mine");

        List<Long> mine = chat.myConversations(BUYER).stream().map(Conversation::id).toList();

        assertEquals(List.of(draft, conversationId), mine, "newest first, draft included");
        assertTrue(chat.myConversations(STRANGER).isEmpty(),
                "a stranger is in no conversation");
    }

    /**
     * Fails if a header read is not gated on participation. The header carries
     * the status, participants and version, which is more than a stranger
     * should learn about a private thread.
     */
    @Test
    void aHeaderIsReadByParticipantsOnly() {
        long conversationId = activeConversation();

        assertEquals(conversationId,
                chat.conversation(conversationId, OWNER).id());
        assertThrows(ForbiddenException.class,
                () -> chat.conversation(conversationId, STRANGER));
    }

    /**
     * Fails if a conversation can be opened about an order the initiator never
     * bought, or about a shop the order does not belong to. The context is what
     * the conversation claims to be about, so it is checked against the order
     * fact rather than trusted from the request.
     */
    @Test
    void aDraftAboutAnOrderTheInitiatorDidNotBuyIsRefused() {
        contexts.order(ORDER, BUYER, SHOP);

        assertThrows(ForbiddenException.class,
                () -> chat.createDraft(STRANGER, "ORDER", ORDER, SHOP, "draft-1"),
                "a stranger may not open a conversation about someone else's order");
        assertThrows(IllegalArgumentException.class,
                () -> chat.createDraft(BUYER, "ORDER", ORDER, SHOP + 1, "draft-2"),
                "the order does not belong to that shop");
        assertThrows(IllegalArgumentException.class,
                () -> chat.createDraft(BUYER, "NOT_A_KIND", ORDER, SHOP, "draft-3"),
                "an unknown context kind is not a conversation");
        assertThrows(IllegalArgumentException.class,
                () -> chat.createDraft(BUYER, "ORDER", 999_999L, SHOP, "draft-4"),
                "an order that does not exist is not a conversation");
    }

    /** Fails if null conversation or attachment inputs reach a switch/prefix. */
    @Test
    void nullConversationInputsAreA400NotA500() {
        assertThrows(IllegalArgumentException.class,
                () -> chat.createDraft(BUYER, null, ORDER, SHOP, "draft-null"));
        assertThrows(IllegalArgumentException.class,
                () -> chat.createDraft(BUYER, "  ", ORDER, SHOP, "draft-blank"));
        long conversationId = activeConversation();
        assertThrows(IllegalArgumentException.class,
                () -> chat.send(conversationId, BUYER, "m-null", "hi",
                        java.util.Arrays.asList((String) null)));
        assertThrows(IllegalArgumentException.class,
                () -> chat.send(conversationId, BUYER, "m-blank", "hi", List.of(" ")));
        assertEquals(0, messages.count());
    }

    /**
     * Fails if a product conversation can name a shop that does not sell the
     * product. The shop is derived from the product, not from the request.
     */
    @Test
    void aDraftAboutAProductMustNameTheProductsShop() {
        contexts.product(PRODUCT, SHOP);

        assertThrows(IllegalArgumentException.class,
                () -> chat.createDraft(BUYER, "PRODUCT", PRODUCT, SHOP + 1, "draft-1"));

        assertTrue(chat.createDraft(BUYER, "PRODUCT", PRODUCT, SHOP, "draft-2") > 0);
    }

    /**
     * Fails if an already-closed conversation can be closed again. CLOSED is
     * terminal, so a second close is not a no-op with a fresh retention clock.
     */
    @Test
    void aClosedConversationCannotBeClosedAgain() {
        long conversationId = activeConversation();
        chat.close(conversationId, BUYER);

        assertThrows(IllegalStateException.class, () -> chat.close(conversationId, OWNER));
    }

    /**
     * Fails if the draft's participant snapshot is the authorization. The shop
     * member list is read again at open, so a member removed between draft and
     * open is not admitted.
     */
    @Test
    void openingSnapshotsTheShopsCurrentContactsNotTheDraft() {
        contacts.put(SHOP, List.of("staff-a", "staff-b"));
        contexts.order(ORDER, BUYER, SHOP);
        long conversationId = chat.createDraft(BUYER, "ORDER", ORDER, SHOP, "draft-1");
        contacts.put(SHOP, List.of("staff-b"));

        chat.open(conversationId, BUYER, 1L);

        Conversation opened = conversations.find(conversationId).orElseThrow();
        assertEquals(Set.of(BUYER, "staff-b"), Set.copyOf(opened.participants()));
        assertThrows(ForbiddenException.class, () -> chat.history(conversationId, "staff-a", 0, 50));
    }

    /**
     * Fails if a read cursor is written by someone who cannot read the
     * conversation, or is not keyed by participant.
     */
    @Test
    void aReadCursorIsPerParticipantAndGuarded() {
        long conversationId = activeConversation();
        DurableMessage message = chat.send(conversationId, BUYER, "m-1", "在吗", List.of());

        assertThrows(ForbiddenException.class,
                () -> chat.markRead(conversationId, STRANGER, message.sequence()));

        chat.markRead(conversationId, OWNER, message.sequence());
        assertEquals(message.sequence(),
                cursors.find(conversationId, OWNER).orElseThrow().lastReadSequence());
        assertTrue(cursors.find(conversationId, BUYER).isEmpty(), "the other participant's cursor is untouched");
    }

    // ---- reports and governance ----

    private final InMemoryReports reports = new InMemoryReports();
    private final InMemoryEvidence evidence = new InMemoryEvidence();
    private final ReportService governance =
            new ReportService(reports, evidence, memberships, audit);

    /**
     * Fails if the evidence is read at adjudication time instead of captured at
     * submit. The report names the version that was reported; a later edit must
     * not change what the adjudicator sees.
     */
    @Test
    void aReportSnapshotsTheEvidenceAtSubmit() {
        evidence.moveContent("REVIEW", 9001L, 2);
        long reportId = governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 2, "cmd-1");

        evidence.moveContent("REVIEW", 9001L, 3);

        assertEquals("evidence:REVIEW:9001:v2", reports.find(reportId).orElseThrow().evidenceRef());
    }

    /**
     * Fails if a customer may adjudicate. Claiming a report for review is a
     * platform action; a customer holds no moderation role.
     */
    @Test
    void aCustomerCannotAdjudicateAReport() {
        long reportId = governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 1, "cmd-1");

        assertThrows(ForbiddenException.class,
                () -> governance.claimForReview(reportId, new Actor(STRANGER, false)));
    }

    /**
     * Fails if a merchant may adjudicate a report about their own shop. The
     * platform operator flag is not enough when the operator is also a member
     * of the reported shop.
     */
    @Test
    void aMerchantCannotAdjudicateAReportAgainstTheirOwnShop() {
        memberships.put(OWNER, SHOP, "OWNER");
        long reportId = governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 1, "cmd-1");

        assertThrows(ForbiddenException.class,
                () -> governance.claimForReview(reportId, new Actor(OWNER, true)));
        assertEquals("submitted", reports.find(reportId).orElseThrow().status());
    }

    /**
     * Fails if a report can skip states or leave the machine. submitted →
     * in_review → actioned → appealed → closed, and every platform step is
     * audited.
     */
    @Test
    void aReportFollowsTheGovernanceStateMachine() {
        long reportId = governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 1, "cmd-1");

        governance.claimForReview(reportId, new Actor(OPERATOR, true));
        assertEquals("in_review", reports.find(reportId).orElseThrow().status());

        governance.action(reportId, new Actor(OPERATOR, true), "隐藏评论");
        assertEquals("actioned", reports.find(reportId).orElseThrow().status());

        governance.appeal(reportId, STRANGER, "我没有辱骂");
        assertEquals("appealed", reports.find(reportId).orElseThrow().status());

        governance.close(reportId, new Actor(OPERATOR, true));
        assertEquals("closed", reports.find(reportId).orElseThrow().status());

        assertEquals(List.of("report.submit", "report.claim", "report.action", "report.appeal",
                "report.close"), audit.actionsFor("report", reportId));
    }

    /**
     * Fails if any subject can appeal a decided report. An appeal is the
     * reporter's own challenge; a stranger filing it would move someone else's
     * case and block its closure.
     */
    @Test
    void onlyTheReporterCanAppeal() {
        long reportId = governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 1, "cmd-1");
        governance.claimForReview(reportId, new Actor(OPERATOR, true));
        governance.action(reportId, new Actor(OPERATOR, true), "隐藏评论");

        assertThrows(ForbiddenException.class,
                () -> governance.appeal(reportId, BUYER, "我替他申诉"));
        assertEquals("actioned", reports.find(reportId).orElseThrow().status());
    }

    /**
     * Fails if a retried report creates a second case. The command key returns
     * the original; the same reporter filing the same reason again is refused.
     */
    @Test
    void aDuplicateReportIsRefused() {
        long first = governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 1, "cmd-1");
        long replay = governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 1, "cmd-1");

        assertEquals(first, replay);
        assertThrows(IllegalStateException.class,
                () -> governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 1, "cmd-2"));
        assertEquals(1, reports.count());
    }

    /**
     * Fails if a rejected report can be actioned, or a submitted one appealed.
     * Appeal follows a decision, and a rejection is final until appealed.
     */
    @Test
    void onlyADecidedReportCanBeAppealed() {
        long reportId = governance.submit(STRANGER, "MESSAGE", 9101L, SHOP, "骚扰", 1, "cmd-1");

        assertThrows(IllegalStateException.class,
                () -> governance.appeal(reportId, STRANGER, "不服"));

        governance.claimForReview(reportId, new Actor(OPERATOR, true));
        governance.reject(reportId, new Actor(OPERATOR, true), "证据不足");
        assertEquals("rejected", reports.find(reportId).orElseThrow().status());

        assertThrows(IllegalStateException.class,
                () -> governance.action(reportId, new Actor(OPERATOR, true), "迟到的处置"));

        governance.appeal(reportId, STRANGER, "补充证据");
        assertEquals("appealed", reports.find(reportId).orElseThrow().status());
    }

    /**
     * Fails if the reporter's own list is not scoped to them, or if a closed
     * case disappears from it. The case is what the reporter reads after it is
     * decided; hiding it then is hiding it exactly when they need it.
     */
    @Test
    void theReporterSeesTheirOwnCasesInEveryStatus() {
        long reportId = governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 1, "cmd-1");
        governance.submit(BUYER, "REVIEW", 9002L, SHOP, "广告", 1, "cmd-2");
        governance.claimForReview(reportId, new Actor(OPERATOR, true));
        governance.reject(reportId, new Actor(OPERATOR, true), "证据不足");
        governance.close(reportId, new Actor(OPERATOR, true));

        assertEquals(List.of(reportId), governance.byReporter(STRANGER).stream()
                .map(Report::id).toList());
        assertEquals(1, governance.byReporter(BUYER).size());
    }

    /**
     * Fails if the platform queue is readable by a non-operator, or if it lists
     * closed cases. A closed case is not work; an appealed one is.
     */
    @Test
    void theOpenQueueIsOperatorsOnlyAndExcludesClosedCases() {
        long closed = governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 1, "cmd-1");
        long appealed = governance.submit(STRANGER, "REVIEW", 9002L, SHOP, "广告", 1, "cmd-2");
        governance.claimForReview(closed, new Actor(OPERATOR, true));
        governance.reject(closed, new Actor(OPERATOR, true), "证据不足");
        governance.close(closed, new Actor(OPERATOR, true));
        governance.claimForReview(appealed, new Actor(OPERATOR, true));
        governance.reject(appealed, new Actor(OPERATOR, true), "证据不足");
        governance.appeal(appealed, STRANGER, "补充证据");

        assertThrows(ForbiddenException.class,
                () -> governance.openQueue(new Actor(STRANGER, false)));
        assertEquals(List.of(appealed), governance.openQueue(new Actor(OPERATOR, true)).stream()
                .map(Report::id).toList());
    }

    /**
     * Fails if a merchant can read a case's timeline, or if the reporter cannot.
     * The trail names every actor and decision; the shop is the subject of the
     * case, not a party to its handling.
     */
    @Test
    void theTimelineIsTheReportersAndThePlatformsOnly() {
        long reportId = governance.submit(STRANGER, "REVIEW", 9001L, SHOP, "辱骂", 1, "cmd-1");
        governance.claimForReview(reportId, new Actor(OPERATOR, true));

        assertThrows(ForbiddenException.class,
                () -> governance.timeline(reportId, BUYER, false));
        assertEquals(List.of("report.submit", "report.claim"),
                governance.timeline(reportId, STRANGER, false).stream()
                        .map(AuditTrail.Entry::action).toList());
        assertEquals(2, governance.timeline(reportId, OPERATOR, true).size());
    }

    // ---- fakes: review ----

    /** The order and product facts a conversation's context is checked against. */
    static final class InMemoryContexts implements ConversationContextPort {
        private final Map<Long, Object[]> orders = new HashMap<>();
        private final Map<Long, Object[]> afterSales = new HashMap<>();
        private final Map<Long, Long> shopByProduct = new HashMap<>();

        void order(long orderId, String buyer, long shopId) {
            orders.put(orderId, new Object[] {buyer, shopId});
        }

        void afterSale(long caseId, String buyer, long shopId) {
            afterSales.put(caseId, new Object[] {buyer, shopId});
        }

        void product(long productId, long shopId) {
            shopByProduct.put(productId, shopId);
        }

        @Override
        public Optional<OrderContext> order(long orderId) {
            Object[] row = orders.get(orderId);
            return row == null
                    ? Optional.empty()
                    : Optional.of(new OrderContext((String) row[0], (Long) row[1]));
        }

        @Override
        public Optional<Long> shopOfProduct(long productId) {
            return Optional.ofNullable(shopByProduct.get(productId));
        }

        @Override
        public Optional<OrderContext> afterSale(long afterSaleId) {
            Object[] row = afterSales.get(afterSaleId);
            return row == null
                    ? Optional.empty()
                    : Optional.of(new OrderContext((String) row[0], (Long) row[1]));
        }
    }

    static final class InMemoryPurchases implements PurchasedLinePort {
        private final Map<String, PurchasedLine> lines = new HashMap<>();

        void put(PurchasedLine line) {
            lines.put(line.orderId() + "|" + line.lineId(), line);
        }

        @Override
        public Optional<PurchasedLine> findLine(long orderId, long lineId) {
            return Optional.ofNullable(lines.get(orderId + "|" + lineId));
        }
    }

    static final class InMemoryReviews implements ReviewRepository {
        private final Map<Long, Review> rows = new LinkedHashMap<>();
        private final Map<String, Long> commandKeys = new HashMap<>();
        private long next = 1;

        @Override
        public Optional<Long> findByCommandKey(String subjectId, long orderId, long lineId,
                String idemKey) {
            return Optional.ofNullable(commandKeys.get(
                    subjectId + "|" + orderId + "|" + lineId + "|" + idemKey));
        }

        @Override
        public boolean existsForLine(long orderId, long lineId, String subjectId) {
            return rows.values().stream().anyMatch(r -> r.orderId() == orderId
                    && r.lineId() == lineId && r.subjectId().equals(subjectId));
        }

        @Override
        public long insert(Review review) {
            long id = next++;
            Review stored = review.withId(id);
            rows.put(id, stored);
            commandKeys.put(stored.subjectId() + "|" + stored.orderId() + "|" + stored.lineId()
                    + "|" + review.commandKey(), id);
            return id;
        }

        @Override
        public Optional<Review> find(long reviewId) {
            return Optional.ofNullable(rows.get(reviewId));
        }

        @Override
        public Optional<Review> findByLine(long orderId, long lineId) {
            return rows.values().stream()
                    .filter(r -> r.orderId() == orderId && r.lineId() == lineId)
                    .findFirst();
        }

        @Override
        public boolean moveStatus(long reviewId, String from, String to, long expectedVersion) {
            Review current = rows.get(reviewId);
            if (current == null || !current.status().equals(from) || current.version() != expectedVersion) {
                return false;
            }
            rows.put(reviewId, current.withStatus(to, expectedVersion + 1));
            return true;
        }

        @Override
        public boolean setVerified(long reviewId, boolean verified) {
            Review current = rows.get(reviewId);
            if (current == null) {
                return false;
            }
            rows.put(reviewId, current.withVerified(verified));
            return true;
        }

        @Override
        public boolean saveReply(long reviewId, String reply, long expectedVersion) {
            Review current = rows.get(reviewId);
            if (current == null || !"PUBLISHED".equals(current.status())
                    || current.version() != expectedVersion) {
                return false;
            }
            rows.put(reviewId, current.withReply(reply, expectedVersion + 1));
            return true;
        }

        @Override
        public List<Review> findBySubject(String subjectId) {
            return rows.values().stream()
                    .filter(r -> r.subjectId().equals(subjectId))
                    .sorted(Comparator.comparingLong(Review::id).reversed())
                    .toList();
        }

        @Override
        public List<Review> findPublishedForShop(long shopId) {
            return rows.values().stream()
                    .filter(r -> r.shopId() == shopId && "PUBLISHED".equals(r.status()))
                    .sorted(Comparator.comparingLong(Review::id).reversed())
                    .toList();
        }

        @Override
        public List<Review> findAllForShop(long shopId) {
            return rows.values().stream()
                    .filter(r -> r.shopId() == shopId)
                    .sorted(Comparator.comparingLong(Review::id).reversed())
                    .toList();
        }

        @Override
        public List<Review> findPendingModeration() {
            return rows.values().stream()
                    .filter(r -> Review.PENDING_MODERATION.equals(r.status()))
                    .sorted(Comparator.comparingLong(Review::id).reversed())
                    .toList();
        }

        int count() {
            return rows.size();
        }
    }

    static final class InMemoryMemberships implements ShopMembershipRepository {
        private final Map<String, ShopMembership> rows = new HashMap<>();

        void put(String subjectId, long shopId, String role) {
            rows.put(subjectId + "|" + shopId, new ShopMembership(subjectId, shopId, role));
        }

        @Override
        public Optional<ShopMembership> find(String subjectId, long shopId) {
            return Optional.ofNullable(rows.get(subjectId + "|" + shopId));
        }
    }

    // ---- fakes: messaging ----

    static final class InMemoryConversations implements ConversationRepository {
        private final Map<Long, Conversation> rows = new LinkedHashMap<>();
        private final Map<String, Long> draftKeys = new HashMap<>();
        private long next = 1;

        void markWorkspace(long conversationId, String workspaceId) {
            rows.put(conversationId, rows.get(conversationId).withWorkspace(workspaceId));
        }

        @Override
        public Optional<Long> findDraftKey(String subjectId, String contextKind, long contextRef,
                String idemKey) {
            return Optional.ofNullable(draftKeys.get(
                    subjectId + "|" + contextKind + "|" + contextRef + "|" + idemKey));
        }

        @Override
        public long insert(Conversation conversation) {
            long id = next++;
            Conversation stored = conversation.withId(id);
            rows.put(id, stored);
            draftKeys.put(stored.initiatorSubjectId() + "|" + stored.contextKind() + "|"
                    + stored.contextRef() + "|" + stored.commandKey(), id);
            return id;
        }

        @Override
        public Optional<Conversation> find(long conversationId) {
            return Optional.ofNullable(rows.get(conversationId));
        }

        @Override
        public List<Conversation> findByParticipant(String subjectId) {
            return rows.values().stream()
                    .filter(c -> c.participant(subjectId))
                    .sorted(Comparator.comparingLong(Conversation::id).reversed())
                    .toList();
        }

        @Override
        public boolean open(long conversationId, List<String> participants, long expectedVersion) {
            Conversation current = rows.get(conversationId);
            if (current == null || !"DRAFT".equals(current.status())
                    || current.version() != expectedVersion) {
                return false;
            }
            rows.put(conversationId, current.withParticipants(participants, expectedVersion + 1)
                    .withStatus("ACTIVE", expectedVersion + 1));
            return true;
        }

        @Override
        public boolean moveStatus(long conversationId, String from, String to, long expectedVersion) {
            Conversation current = rows.get(conversationId);
            if (current == null || !current.status().equals(from) || current.version() != expectedVersion) {
                return false;
            }
            Conversation moved = current.withStatus(to, expectedVersion + 1);
            rows.put(conversationId, "ACTIVE".equals(to) ? moved.withBlockerCleared(expectedVersion + 1) : moved);
            return true;
        }

        @Override
        public boolean block(long conversationId, String blockedBy, long expectedVersion) {
            Conversation current = rows.get(conversationId);
            if (current == null || !"ACTIVE".equals(current.status())
                    || current.version() != expectedVersion) {
                return false;
            }
            rows.put(conversationId, current.withBlockedBy(blockedBy, expectedVersion + 1));
            return true;
        }
    }

    static final class InMemoryMessages implements MessageRepository {
        private final List<DurableMessage> rows = new ArrayList<>();
        private final Map<String, DurableMessage> byClientId = new HashMap<>();
        private long nextId = 1;
        private long nextSequence = 1;
        boolean failNextAppend;

        @Override
        public Optional<DurableMessage> findByClientId(long conversationId, String senderSubjectId,
                String clientMessageId) {
            return Optional.ofNullable(byClientId.get(
                    conversationId + "|" + senderSubjectId + "|" + clientMessageId));
        }

        @Override
        public DurableMessage append(long conversationId, String senderSubjectId,
                String clientMessageId, String body, List<String> attachmentRefs) {
            if (failNextAppend) {
                failNextAppend = false;
                throw new IllegalStateException("the database is unavailable");
            }
            DurableMessage message = new DurableMessage(nextId++, conversationId, nextSequence++,
                    senderSubjectId, body, List.copyOf(attachmentRefs), "2026-12-01T00:00:00Z");
            rows.add(message);
            byClientId.put(conversationId + "|" + senderSubjectId + "|" + clientMessageId, message);
            return message;
        }

        @Override
        public List<DurableMessage> after(long conversationId, long afterSequence, int limit) {
            return rows.stream()
                    .filter(m -> m.conversationId() == conversationId && m.sequence() > afterSequence)
                    .sorted(Comparator.comparingLong(DurableMessage::sequence))
                    .limit(limit)
                    .toList();
        }

        int count() {
            return rows.size();
        }
    }

    static final class RecordingDelivery implements RealtimeDelivery {
        final List<DurableMessage> delivered = new ArrayList<>();
        boolean failNext;

        @Override
        public void deliver(DurableMessage message, List<String> participants) {
            if (failNext) {
                failNext = false;
                throw new IllegalStateException("the socket is down");
            }
            delivered.add(message);
        }
    }

    static final class InMemoryAttachments implements AttachmentScope {
        @Override
        public boolean allows(long conversationId, String attachmentRef) {
            return attachmentRef.startsWith("att:" + conversationId + ":");
        }
    }

    static final class InMemoryContacts implements ShopContactDirectory {
        private final Map<Long, List<String>> contacts = new HashMap<>();

        void put(long shopId, List<String> subjects) {
            contacts.put(shopId, List.copyOf(subjects));
        }

        @Override
        public List<String> contactableSubjects(long shopId) {
            return contacts.getOrDefault(shopId, List.of());
        }
    }

    static final class InMemoryCursors implements ReadCursorRepository {
        private final Map<String, ReadCursor> rows = new HashMap<>();

        @Override
        public void save(ReadCursor cursor) {
            rows.put(cursor.conversationId() + "|" + cursor.subjectId(), cursor);
        }

        @Override
        public Optional<ReadCursor> find(long conversationId, String subjectId) {
            return Optional.ofNullable(rows.get(conversationId + "|" + subjectId));
        }
    }

    // ---- fakes: governance ----

    static final class InMemoryReports implements ReportRepository {
        private final Map<Long, Report> rows = new LinkedHashMap<>();
        private final Map<String, Long> commandKeys = new HashMap<>();
        private long next = 1;

        @Override
        public Optional<Long> findByCommandKey(String reporter, String targetType, long targetId,
                String reason, String idemKey) {
            return Optional.ofNullable(commandKeys.get(
                    reporter + "|" + targetType + "|" + targetId + "|" + reason + "|" + idemKey));
        }

        @Override
        public boolean existsOpenFor(String reporter, String targetType, long targetId,
                String reason) {
            return rows.values().stream().anyMatch(r -> r.reporterSubjectId().equals(reporter)
                    && r.targetType().equals(targetType) && r.targetId() == targetId
                    && r.reason().equals(reason) && !"closed".equals(r.status()));
        }

        @Override
        public long insert(Report report) {
            long id = next++;
            Report stored = report.withId(id);
            rows.put(id, stored);
            commandKeys.put(stored.reporterSubjectId() + "|" + stored.targetType() + "|"
                    + stored.targetId() + "|" + stored.reason() + "|" + report.commandKey(), id);
            return id;
        }

        @Override
        public Optional<Report> find(long reportId) {
            return Optional.ofNullable(rows.get(reportId));
        }

        @Override
        public List<Report> findByReporter(String reporterSubjectId) {
            return rows.values().stream()
                    .filter(r -> r.reporterSubjectId().equals(reporterSubjectId))
                    .sorted(Comparator.comparingLong(Report::id).reversed())
                    .toList();
        }

        @Override
        public List<Report> findOpen() {
            return rows.values().stream()
                    .filter(r -> !"closed".equals(r.status()))
                    .sorted(Comparator.comparingLong(Report::id).reversed())
                    .toList();
        }

        @Override
        public boolean move(long reportId, String from, String to) {
            Report current = rows.get(reportId);
            if (current == null || !current.status().equals(from)) {
                return false;
            }
            rows.put(reportId, current.withStatus(to));
            return true;
        }

        int count() {
            return rows.size();
        }
    }

    static final class InMemoryEvidence implements EvidenceStore {
        private final Map<String, Integer> versions = new HashMap<>();

        void moveContent(String targetType, long targetId, int version) {
            versions.put(targetType + "|" + targetId, version);
        }

        @Override
        public long shopIdFor(String targetType, long targetId) {
            return SHOP;
        }

        @Override
        public String snapshot(String targetType, long targetId, long contentVersion) {
            versions.merge(targetType + "|" + targetId, 1, (a, b) -> a);
            return "evidence:" + targetType + ":" + targetId + ":v" + contentVersion;
        }
    }
}
