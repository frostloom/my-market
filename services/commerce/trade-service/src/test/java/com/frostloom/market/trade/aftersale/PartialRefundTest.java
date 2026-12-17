package com.frostloom.market.trade.aftersale;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.fulfillment.BillingPort;
import com.frostloom.market.trade.fulfillment.BillingRefusalException;
import com.frostloom.market.trade.fulfillment.ExternalOutcomeUnknownException;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * After-sale requests, partial refunds and the channel refund intent.
 *
 * <p>The rules here are about a budget that must not be spent twice. A buyer can
 * ask for three units of a five-unit line; a second request can ask for two
 * more, but a third asking for one must be refused even though the line still
 * shows five units. The reservation is the authority, and it is taken in the
 * same conditional write that creates the request.
 *
 * <p>Each test names the production change that would make it fail.
 */
class PartialRefundTest {

    private static final long LINE = 7L;
    private static final String BUYER = "subject-1";
    private static final String SHOP_ACTOR = "operator";

    /**
     * The membership the merchant decisions run against: the operator owns
     * shop 9, which is the line's shop, and nobody else belongs to anything.
     */
    private static final com.frostloom.market.merchant.ShopMembershipService MEMBERSHIPS =
            new com.frostloom.market.merchant.ShopMembershipService((subjectId, shopId) ->
                    SHOP_ACTOR.equals(subjectId) && shopId == 9L
                            ? java.util.Optional.of(new com.frostloom.market.account.ShopMembership(
                                    subjectId, shopId, "OWNER"))
                            : java.util.Optional.empty());

    private final InMemoryAfterSales requests = new InMemoryAfterSales();
    private final InMemoryPaidLines lines = new InMemoryPaidLines();
    private final FakeRefundChannel channel = new FakeRefundChannel();
    private final FakeBilling billing = new FakeBilling();
    private final AfterSaleService service = new AfterSaleService(requests, lines, channel, billing, MEMBERSHIPS);

    /** A paid line of three units at 100 fen each, with its confirm-time snapshot. */
    private void aPaidLineOfThreeUnits() {
        lines.add(LINE, BUYER, 9L, 3L, 300L, "PAID");
    }

    /**
     * The bound Review Focus case: three units refunded is the whole line, and a
     * fourth is refused.
     *
     * <p>The refusal is what makes the budget real. Without it a buyer can ask
     * for the same three units again and be paid twice for goods they bought
     * once.
     */
    @Test
    void partialRefundNeverExceedsLineQuantity() {
        aPaidLineOfThreeUnits();
        long first = service.requestAfterSale(BUYER, LINE, 3, "damaged", "cmd-1");
        service.merchantDecision(SHOP_ACTOR, first, AfterSaleDecision.APPROVE, 0L);
        service.executeRefund(first, 1L);

        assertEquals(3, requests.refundedQuantity(LINE), "three units are refunded");
        assertThrows(IllegalStateException.class,
                () -> service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-2"));
    }

    /**
     * Fails if the remaining budget is not what bounds a second request. Two
     * units and then one is the whole line; a third request has nothing left.
     */
    @Test
    void aSecondRequestSpendsOnlyTheRemainingBudget() {
        aPaidLineOfThreeUnits();
        long first = service.requestAfterSale(BUYER, LINE, 2, "damaged", "cmd-3");
        long second = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-4");

        assertEquals(2, requests.requestQuantity(first), "the first request reserves two");
        assertEquals(1, requests.requestQuantity(second), "the second reserves the remainder");
        assertThrows(IllegalStateException.class,
                () -> service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-5"));
    }

    /**
     * Fails if a pending request's reservation is ignored. An in-flight refund
     * still occupies its units: counting only completed refunds would let two
     * concurrent requests both spend the last unit.
     */
    @Test
    void aPendingRequestOccupiesItsUnits() {
        aPaidLineOfThreeUnits();
        service.requestAfterSale(BUYER, LINE, 3, "damaged", "cmd-6");

        assertThrows(IllegalStateException.class,
                () -> service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-7"),
                "a pending request has already spent the budget");
    }

    /**
     * Fails if a buyer can request an after-sale on someone else's line. The
     * buyer is resolved from the auth context, never from the request body, and
     * the line's owner must match.
     */
    @Test
    void aBuyerCannotRequestAfterSaleOnAnotherBuyersLine() {
        aPaidLineOfThreeUnits();

        assertThrows(com.frostloom.market.trade.checkout.ForbiddenException.class,
                () -> service.requestAfterSale("subject-2", LINE, 1, "damaged", "cmd-8"));
        assertEquals(0, requests.count(), "a refused request creates nothing");
    }

    /**
     * Fails if an unpaid line can be refunded. There is no money to return, and
     * creating a refund intent would make the ledger disagree with the payment.
     */
    @Test
    void anUnpaidLineCannotBeRefunded() {
        lines.add(LINE, BUYER, 9L, 3L, 300L, "PENDING_PAYMENT");

        assertThrows(IllegalStateException.class,
                () -> service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-9"));
    }

    /**
     * Fails if a quantity of zero or more than the line is accepted. Zero units
     * is not a refund, and more than the line is the over-refund the budget
     * exists to stop.
     */
    @Test
    void theRequestedQuantityMustBeWithinTheLine() {
        aPaidLineOfThreeUnits();

        assertThrows(IllegalArgumentException.class,
                () -> service.requestAfterSale(BUYER, LINE, 0, "damaged", "cmd-10"));
        assertThrows(IllegalArgumentException.class,
                () -> service.requestAfterSale(BUYER, LINE, 4, "damaged", "cmd-11"));
    }

    /**
     * Fails if a merchant can approve its own after-sale without the right role,
     * or if approval is not bound to the version the merchant read. The version
     * is what stops two operators approving one request twice.
     */
    @Test
    void approvalRequiresTheShopActorAndTheExpectedVersion() {
        aPaidLineOfThreeUnits();
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-12");

        assertThrows(com.frostloom.market.trade.checkout.ForbiddenException.class,
                () -> service.merchantDecision("stranger", requestId, AfterSaleDecision.APPROVE, 0L),
                "a non-member cannot approve this request");

        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        // The request is now REFUNDING at the same version; a second decision
        // at that version must be refused because the status has moved.
        assertThrows(IllegalStateException.class,
                () -> service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L),
                "a second approval at the same version must be refused");
    }

    /**
     * Fails if a decision can be applied at a version the merchant did not read.
     * Two operators reading version 0 must not both decide the request.
     */
    @Test
    void aDecisionAtAStaleVersionIsRefused() {
        aPaidLineOfThreeUnits();
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-13");

        assertThrows(IllegalStateException.class,
                () -> service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 7L),
                "the merchant read version 7, which is not the request's version");
    }

    /**
     * Fails if a rejected request keeps its reservation. A rejection releases
     * the budget, or the buyer can never refund those units.
     */
    @Test
    void aRejectedRequestReleasesItsBudget() {
        aPaidLineOfThreeUnits();
        long rejected = service.requestAfterSale(BUYER, LINE, 3, "damaged", "cmd-14");
        service.merchantDecision(SHOP_ACTOR, rejected, AfterSaleDecision.REJECT, 0L);

        long accepted = service.requestAfterSale(BUYER, LINE, 3, "damaged", "cmd-15");
        assertEquals(3, requests.requestQuantity(accepted), "the released budget is spendable again");
    }

    /**
     * Fails if a refund is computed from the line total divided naively. Three
     * units of a 1000-fen line pay 334, 333 and 333: two refunds must add up to
     * exactly the line's paid amount, never 1001 or 999.
     */
    @Test
    void splitRefundsSumToTheLinePaidAmount() {
        lines.add(LINE, BUYER, 9L, 3L, 1000L, "PAID");
        long first = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-16");
        service.merchantDecision(SHOP_ACTOR, first, AfterSaleDecision.APPROVE, 0L);
        service.executeRefund(first, 1L);
        long second = service.requestAfterSale(BUYER, LINE, 2, "damaged", "cmd-17");
        service.merchantDecision(SHOP_ACTOR, second, AfterSaleDecision.APPROVE, 0L);
        service.executeRefund(second, 1L);

        assertEquals(1000L, requests.refundedCents(LINE), "the parts must sum to the whole");
        assertEquals(334L, channel.refunded(first), "the first unit carries the remainder fen");
        assertEquals(666L, channel.refunded(second), "the rest is exact");
    }

    /**
     * Fails if a refund is executed before approval. An unapproved request has
     * no authority behind it, and paying it would let a buyer refund themselves.
     */
    @Test
    void aRefundCannotExecuteBeforeApproval() {
        aPaidLineOfThreeUnits();
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-18");

        assertThrows(IllegalStateException.class, () -> service.executeRefund(requestId, 1L));
        assertEquals(0, channel.calls, "an unapproved refund must not reach the channel");
    }

    /**
     * Fails if a refund can be executed twice. The request's own state is the
     * deduplicator: a redelivered wake-up for a succeeded refund is a no-op.
     */
    @Test
    void aSucceededRefundIsNotExecutedAgain() {
        aPaidLineOfThreeUnits();
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-19");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        long generation = requests.requestGeneration(requestId);
        service.executeRefund(requestId, generation);
        service.executeRefund(requestId, generation);

        assertEquals(1, channel.calls, "the channel is asked once");
        assertEquals(1, requests.refundedQuantity(LINE));
    }

    /**
     * Fails if a stale execution generation can act. Two workers can wake for
     * one refund after a crash; only the lease holder may submit it.
     */
    @Test
    void aStaleExecutionGenerationCannotAct() {
        aPaidLineOfThreeUnits();
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-20");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);

        assertThrows(IllegalStateException.class, () -> service.executeRefund(requestId, 0L),
                "the refund is at generation 1; a generation-0 worker must be refused");
        assertEquals(0, channel.calls);
    }

    /**
     * Fails if an ambiguous channel result is treated as a failure and the money
     * is refunded a second time. The request stays in flight and is retried with
     * the same refund reference, which the channel's own key makes a no-op.
     */
    @Test
    void anUnknownChannelOutcomeIsRetriedWithTheSameRef() {
        aPaidLineOfThreeUnits();
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-21");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        channel.commitThenLoseTheResponse = true;

        assertThrows(ExternalOutcomeUnknownException.class, () -> service.executeRefund(requestId, 1L));
        assertEquals("REFUND_UNKNOWN", requests.status(requestId),
                "an unknown outcome is a state, not a failure");

        service.executeRefund(requestId, 1L);
        assertEquals(1, channel.refunds.size(), "the retry converges on the one refund");
        assertEquals("SUCCEEDED", requests.status(requestId));
    }

    /**
     * Fails if a definite channel refusal is retried forever. The request stays
     * REFUNDING with its budget held, and the failure is reported.
     */
    @Test
    void aDefiniteChannelRefusalKeepsTheBudgetAndReports() {
        aPaidLineOfThreeUnits();
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-22");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        channel.refuseNext = true;

        assertThrows(ChannelRefusalException.class, () -> service.executeRefund(requestId, 1L));
        assertEquals("REFUNDING", requests.status(requestId), "the budget stays occupied");
        assertEquals(0, requests.refundedQuantity(LINE));
    }

    /**
     * Fails if an AI line's refund skips the Billing reversal. The channel
     * refund returns the cash; Billing must still take the credit back, and the
     * reversal's reference is the stable one, not the channel's.
     */
    @Test
    void anAiLineReversesTheGrantBeforeSucceeding() {
        lines.add(LINE, BUYER, 9L, 1L, 5000L, "PAID", "AI_CREDIT", 42L);
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "not wanted", "cmd-23");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        billing.balance = 5000L;

        service.executeRefund(requestId, 1L);

        assertEquals(1, billing.reverseCalls, "the AI grant is reversed once");
        assertEquals("mall-refund:" + requestId, billing.lastRefundRef,
                "the reversal uses the request's own stable reference");
        assertEquals("SUCCEEDED", requests.status(requestId));
    }

    /**
     * Fails if an AI reversal that comes back short is treated as a failure. The
     * buyer may have spent part of the credit; Billing returns what is left, and
     * the refund still completes with that amount recorded.
     */
    @Test
    void aPartialAiReversalStillCompletes() {
        lines.add(LINE, BUYER, 9L, 1L, 5000L, "PAID", "AI_CREDIT", 42L);
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "not wanted", "cmd-24");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        billing.balance = 1200L;

        service.executeRefund(requestId, 1L);

        assertEquals(1200L, requests.reversedCents(requestId),
                "the reversal records what Billing gave back");
        assertEquals("SUCCEEDED", requests.status(requestId));
    }

    /**
     * Fails if a Billing refusal is swallowed. A refusal is an answer: the
     * channel must not be asked to refund cash whose credit could not be
     * reversed, or the two ledgers disagree by the whole amount.
     */
    @Test
    void aBillingRefusalStopsBeforeTheChannel() {
        lines.add(LINE, BUYER, 9L, 1L, 5000L, "PAID", "AI_CREDIT", 42L);
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "not wanted", "cmd-25");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        billing.refuseNext = true;

        assertThrows(BillingRefusalException.class, () -> service.executeRefund(requestId, 1L));
        assertEquals(0, channel.calls, "no cash moves when the credit cannot be reversed");
    }

    /**
     * Fails if two distinct refunds of the same size on one line share a refund
     * reference. The reference is the channel's idempotency key, so a collision
     * makes the second refund a silent no-op: the channel returns the first
     * refund, Billing reverses nothing, yet the request is marked SUCCEEDED and
     * the unit is consumed. The buyer is under-refunded and the ledger says
     * otherwise.
     */
    @Test
    void twoRefundsOfTheSameSizeGetDistinctRefs() {
        aPaidLineOfThreeUnits();
        long first = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-26");
        long second = service.requestAfterSale(BUYER, LINE, 1, "broken", "cmd-27");
        service.merchantDecision(SHOP_ACTOR, first, AfterSaleDecision.APPROVE, 0L);
        service.merchantDecision(SHOP_ACTOR, second, AfterSaleDecision.APPROVE, 0L);

        service.executeRefund(first, 1L);
        service.executeRefund(second, 1L);

        assertTrue(first != second, "the two commands are distinct requests");
        assertEquals(2, channel.refunds.size(),
                "each request gets its own channel refund, keyed by its own reference");
        assertEquals(200L, requests.refundedCents(LINE), "both units are paid back");
    }

    /**
     * Fails if a retried buyer command that already succeeded is returned as a
     * replay instead of being treated as a new request.
     *
     * <p>A buyer refunding a second unit with the same reason and quantity is
     * asking for a second refund, not repeating the first. Keying the replay on
     * {@code (subject, line, reason, quantity)} conflated the two: the buyer got
     * the old request id back with no refund and no error.
     */
    @Test
    void aSecondRefundOfTheSameSizeWithTheSameReasonIsANewRequest() {
        aPaidLineOfThreeUnits();
        long first = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-28");
        service.merchantDecision(SHOP_ACTOR, first, AfterSaleDecision.APPROVE, 0L);
        service.executeRefund(first, 1L);

        long second = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-29");
        service.merchantDecision(SHOP_ACTOR, second, AfterSaleDecision.APPROVE, 0L);
        service.executeRefund(second, 1L);

        assertTrue(first != second, "a second unit is a second request");
        assertEquals(200L, requests.refundedCents(LINE), "both units are refunded");
    }

    /**
     * Fails if the refund offset counts only settled units. Two requests created
     * before either settles must each claim different units; counting only
     * succeeded units makes both claim unit 0, and the two partials sum to more
     * than the line's paid amount.
     */
    @Test
    void pendingRequestsClaimDifferentUnits() {
        // 1000 fen over three units: units are 334, 333, 333.
        lines.add(LINE, BUYER, 9L, 3L, 1000L, "PAID");
        long first = service.requestAfterSale(BUYER, LINE, 1, "damaged", "cmd-30");
        long second = service.requestAfterSale(BUYER, LINE, 2, "damaged", "cmd-31");
        service.merchantDecision(SHOP_ACTOR, first, AfterSaleDecision.APPROVE, 0L);
        service.merchantDecision(SHOP_ACTOR, second, AfterSaleDecision.APPROVE, 0L);

        service.executeRefund(first, 1L);
        service.executeRefund(second, 1L);

        assertEquals(1000L, requests.refundedCents(LINE),
                "the two partial refunds sum to exactly the line's paid amount, not more");
    }

    // ---- fakes ----

    static final class InMemoryPaidLines implements PaidLinePort {
        private final Map<Long, Line> lines = new HashMap<>();

        void add(long lineId, String subjectId, long shopId, long quantity, long paidCents, String state) {
            add(lineId, subjectId, shopId, quantity, paidCents, state, null, 0L);
        }

        void add(long lineId, String subjectId, long shopId, long quantity, long paidCents, String state,
                String kind, long tenantId) {
            lines.put(lineId, new Line(lineId, subjectId, shopId, quantity, paidCents, state, kind, tenantId));
        }

        @Override
        public Optional<Line> findLine(long lineId) {
            return Optional.ofNullable(lines.get(lineId));
        }
    }

    static final class InMemoryAfterSales implements AfterSaleRepository {
        private final Map<Long, Request> rows = new HashMap<>();
        private final Map<Long, Integer> refundedByLine = new HashMap<>();
        private final Map<String, Long> keys = new HashMap<>();
        private long next = 1;

        @Override
        public long reserveAndCreate(long lineId, String subjectId, long shopId, int quantity,
                String reason, String commandKey, int unitOffset, long refundCents) {
            // A retried command returns the original; the command key, not the
            // reason and quantity, is what identifies it.
            Long replay = keys.get(subjectId + "\u0000" + commandKey);
            if (replay != null) {
                return replay;
            }
            Request request = new Request(next++, lineId, subjectId, shopId, quantity, reason,
                    refundCents, "REQUESTED", 0L, 0, 1L);
            rows.put(request.requestId(), request);
            keys.put(subjectId + "\u0000" + commandKey, request.requestId());
            return request.requestId();
        }

        @Override
        public Optional<Request> find(long requestId) {
            return Optional.ofNullable(rows.get(requestId));
        }

        @Override
        public void save(Request request) {
            rows.put(request.requestId(), request);
        }

        @Override
        public void saveRejecting(Request request) {
            rows.put(request.requestId(), request);
        }

        @Override
        public int reservedQuantity(long lineId) {
            return rows.values().stream()
                    .filter(r -> r.lineId() == lineId)
                    .filter(r -> !List.of("REJECTED", "CANCELLED", "SUCCEEDED").contains(r.status()))
                    .mapToInt(Request::quantity)
                    .sum();
        }

        @Override
        public int refundedQuantity(long lineId) {
            return refundedByLine.getOrDefault(lineId, 0);
        }

        @Override
        public void recordRefunded(long lineId, int quantity) {
            refundedByLine.merge(lineId, quantity, Integer::sum);
        }

        @Override
        public void recordReversed(long requestId, long reversedCents) {
            Request request = rows.get(requestId);
            rows.put(requestId, request.withReversed(request.reversedCents() + reversedCents));
        }

        int count() {
            return rows.size();
        }

        int requestQuantity(long requestId) {
            return rows.get(requestId).quantity();
        }

        String status(long requestId) {
            return rows.get(requestId).status();
        }

        long refundedCents(long lineId) {
            return rows.values().stream()
                    .filter(r -> r.lineId() == lineId && "SUCCEEDED".equals(r.status()))
                    .mapToLong(Request::refundCents)
                    .sum();
        }

        long reversedCents(long requestId) {
            return rows.get(requestId).reversedCents();
        }

        long requestGeneration(long requestId) {
            return rows.get(requestId).generation();
        }
    }

    static final class FakeRefundChannel implements RefundChannel {
        private final Map<String, Long> refunds = new HashMap<>();
        private final Map<Long, Long> byRequest = new HashMap<>();
        boolean commitThenLoseTheResponse;
        boolean refuseNext;
        int calls;

        @Override
        public long refund(long requestId, long amountCents, String refundRef) {
            calls++;
            boolean first = !refunds.containsKey(refundRef);
            if (first) {
                refunds.put(refundRef, amountCents);
                byRequest.put(requestId, amountCents);
            }
            if (refuseNext) {
                refuseNext = false;
                throw new ChannelRefusalException("the channel refused " + refundRef);
            }
            if (commitThenLoseTheResponse) {
                commitThenLoseTheResponse = false;
                throw new ExternalOutcomeUnknownException("refund timed out after acceptance");
            }
            return refunds.get(refundRef);
        }

        long refunded(long requestId) {
            return byRequest.getOrDefault(requestId, 0L);
        }
    }

    /**
     * Fails if a subscription line's refund never reaches Billing. The market
     * gives the buyer their money back, so the renewal must stop in the same
     * breath: an order that was refunded but keeps auto-renewing charges the
     * buyer for something the market has already returned.
     */
    @Test
    void aSubscriptionLineCancelsTheRenewalBeforeSucceeding() {
        lines.add(LINE, BUYER, 9L, 1L, 9900L, "PAID", "SUBSCRIPTION", 42L);
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "changed my mind", "cmd-33");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);

        service.executeRefund(requestId, 1L);

        assertEquals(1, billing.cancelCalls, "the renewal is cancelled once");
        assertEquals("mall-refund:" + requestId, billing.lastCancelRef,
                "the cancellation uses the request's own stable reference");
        assertEquals("SUCCEEDED", requests.status(requestId));
    }

    /**
     * Fails if a subscription refund reverses credit it never granted.
     *
     * <p>Billing's rule is "refund equals cancellation": the period already
     * paid for is kept to its end and no cash moves from the balance. A
     * reversal here would debit a tenant for money the channel is refunding
     * separately, so the buyer would be paid twice out of one balance.
     */
    @Test
    void aSubscriptionRefundDoesNotReverseTheBalance() {
        lines.add(LINE, BUYER, 9L, 1L, 9900L, "PAID", "SUBSCRIPTION", 42L);
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "changed my mind", "cmd-34");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        billing.balance = 50000L;

        service.executeRefund(requestId, 1L);

        assertEquals(0, billing.reverseCalls,
                "a cancellation moves no money, so nothing is reversed");
        assertEquals(1, billing.cancelCalls,
                "the renewal is still cancelled; not reversing is not the same as not calling");
        assertEquals(0L, requests.reversedCents(requestId),
                "the refund records no reversal for a subscription line");
        assertEquals(50000L, billing.balance, "the tenant's balance is untouched");
    }

    /**
     * Fails if a Billing refusal on the cancellation is swallowed. The refusal
     * is an answer: the renewal is still live, so the channel must not hand
     * cash back for a subscription that will keep charging.
     */
    @Test
    void aCancellationRefusalStopsBeforeTheChannel() {
        lines.add(LINE, BUYER, 9L, 1L, 9900L, "PAID", "SUBSCRIPTION", 42L);
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "changed my mind", "cmd-35");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        billing.refuseCancel = true;

        assertThrows(BillingRefusalException.class, () -> service.executeRefund(requestId, 1L));
        assertEquals(0, channel.calls, "no cash moves when the renewal cannot be cancelled");
    }

    /**
     * Fails if a replay of an already-converged cancellation is treated as an
     * error. Billing answers cancelled=false for a subscription it had already
     * cancelled; that is the state the caller wanted, so the refund proceeds.
     */
    @Test
    void anAlreadyCancelledSubscriptionStillCompletesTheRefund() {
        lines.add(LINE, BUYER, 9L, 1L, 9900L, "PAID", "SUBSCRIPTION", 42L);
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "changed my mind", "cmd-36");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        billing.cancelled = false;

        service.executeRefund(requestId, 1L);

        assertEquals(1, billing.cancelCalls,
                "the cancellation is attempted even though it had already converged");
        assertEquals("SUCCEEDED", requests.status(requestId),
                "an already-cancelled subscription converges rather than failing");
    }

    /**
     * Fails if an AI line with no beneficiary workspace reaches Billing.
     *
     * <p>The grant path refuses to schedule such a line, so one cannot
     * normally exist; if it does, Billing answers "tenant_id must be positive"
     * and the operator reads that as a caller bug rather than the data defect
     * it is. The refund stops before the call and names the line.
     */
    @Test
    void anAiLineWithoutAWorkspaceFailsBeforeBilling() {
        lines.add(LINE, BUYER, 9L, 1L, 9900L, "PAID", "SUBSCRIPTION", 0L);
        long requestId = service.requestAfterSale(BUYER, LINE, 1, "changed my mind", "cmd-37");
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);

        IllegalStateException failure = assertThrows(IllegalStateException.class,
                () -> service.executeRefund(requestId, 1L));
        assertTrue(failure.getMessage().contains("no beneficiary workspace"),
                "the message names the data defect, not a Billing argument error");
        assertEquals(0, billing.cancelCalls, "Billing is never asked about tenant 0");
        assertEquals(0, channel.calls, "no cash moves");
    }

    static final class FakeBilling implements BillingPort {
        long balance;
        boolean refuseNext;
        int reverseCalls;
        String lastRefundRef;
        /** What Billing answers for a cancellation; false models "already cancelled". */
        boolean cancelled = true;
        /** Whether the next cancellation is refused instead of converging. */
        boolean refuseCancel;
        int cancelCalls;
        String lastCancelRef;

        @Override
        public CreditOutcome credit(long tenantId, long amountCents, com.frostloom.market.trade.fulfillment.FulfillmentRef ref) {
            throw new UnsupportedOperationException("not used by after-sale");
        }

        @Override
        public SubscriptionOutcome activateSubscription(long tenantId, long planId,
                com.frostloom.market.trade.fulfillment.FulfillmentRef ref) {
            throw new UnsupportedOperationException("not used by after-sale");
        }

        @Override
        public RefundOutcome refund(long tenantId, long amountCents, String refundRef) {
            reverseCalls++;
            lastRefundRef = refundRef;
            if (refuseNext) {
                refuseNext = false;
                throw new BillingRefusalException("the credit is already consumed", null);
            }
            long refunded = Math.min(amountCents, balance);
            balance -= refunded;
            return new RefundOutcome(refunded);
        }

        @Override
        public CancellationOutcome cancelSubscription(long tenantId, String cancelRef) {
            cancelCalls++;
            lastCancelRef = cancelRef;
            if (refuseCancel) {
                refuseCancel = false;
                throw new BillingRefusalException("the subscription is not cancellable", null);
            }
            return new CancellationOutcome(cancelled);
        }
    }
}
