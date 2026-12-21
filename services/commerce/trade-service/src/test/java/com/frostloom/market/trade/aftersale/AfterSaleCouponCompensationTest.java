package com.frostloom.market.trade.aftersale;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNull;

import com.frostloom.market.trade.checkout.CouponPort;
import com.frostloom.market.trade.fulfillment.BillingPort;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * Refund coupon compensation judged by the frozen checkout rule.
 *
 * <p>A full refund of the whole checkout may issue one replacement when the
 * rule frozen at confirm allowed it. A partial refund never defaults to
 * replacing the whole coupon. The refund's SUCCEEDED state is written before
 * the ledger call, so a ledger failure leaves a PENDING intent rather than
 * changing the refund result.
 */
class AfterSaleCouponCompensationTest {

    private static final String BUYER = "subject-1";
    private static final String SHOP_ACTOR = "operator";
    private static final long SHOP = 9L;

    private static final com.frostloom.market.merchant.ShopMembershipService MEMBERSHIPS =
            new com.frostloom.market.merchant.ShopMembershipService((subjectId, shopId) ->
                    SHOP_ACTOR.equals(subjectId) && shopId == SHOP
                            ? Optional.of(new com.frostloom.market.account.ShopMembership(
                                    subjectId, shopId, "OWNER"))
                            : Optional.empty());

    private final Store store = new Store();
    private final Coupons coupons = new Coupons();
    private final AfterSaleService service = new AfterSaleService(store, store,
            (id, amount, ref) -> amount, new NoBilling(), MEMBERSHIPS,
            com.frostloom.market.trade.analytics.TradeFactRecorder.none(),
            RefundTransactions.direct(), coupons);

    @Test
    void aFullRefundOfACompensableCheckoutIssuesOneReplacementFromTheFrozenRule() {
        long line = store.addLine(1L, 10L, 1, 1000L);
        store.couponOn(1L, 55L, true);
        long requestId = approveAndRefund(line, 1, "cmd-1");

        assertEquals("SUCCEEDED", store.status(requestId));
        assertEquals(1, coupons.calls.size(), "the ledger is asked once");
        assertEquals(true, coupons.calls.get(0).allowed(), "the frozen rule allows the replacement");
        assertEquals("ISSUED", store.compensationStatus(requestId, 55L));
        assertEquals(9001L, store.replacementOf(requestId, 55L));
    }

    @Test
    void aPartialRefundRecordsNoWholeCouponReplacement() {
        long line = store.addLine(1L, 10L, 3, 3000L);
        store.couponOn(1L, 55L, true);
        long requestId = approveAndRefund(line, 1, "cmd-2");

        assertEquals("SUCCEEDED", store.status(requestId));
        assertEquals(false, coupons.calls.get(0).allowed(),
                "a partial refund does not replace the whole coupon");
        assertEquals("NOT_ALLOWED", store.compensationStatus(requestId, 55L));
        assertNull(store.replacementOf(requestId, 55L));
    }

    @Test
    void aFrozenRuleThatDisallowsCompensationIssuesNothingEvenOnFullRefund() {
        long line = store.addLine(1L, 10L, 1, 1000L);
        store.couponOn(1L, 55L, false);
        long requestId = approveAndRefund(line, 1, "cmd-3");

        assertEquals(false, coupons.calls.get(0).allowed(),
                "the frozen rule disallows the replacement");
        assertEquals("NOT_ALLOWED", store.compensationStatus(requestId, 55L));
        assertNull(store.replacementOf(requestId, 55L));
    }

    @Test
    void aMultiLineCheckoutCompensatesOnlyWhenEveryUnitIsRefunded() {
        long first = store.addLine(1L, 10L, 1, 1000L);
        long second = store.addLine(1L, 10L, 1, 1000L);
        store.couponOn(1L, 55L, true);

        long firstRequest = approveAndRefund(first, 1, "cmd-4");
        assertEquals(false, coupons.calls.get(0).allowed(),
                "another line is still unrefunded");
        assertEquals("NOT_ALLOWED", store.compensationStatus(firstRequest, 55L));

        long secondRequest = approveAndRefund(second, 1, "cmd-5");
        assertEquals(true, coupons.calls.get(1).allowed(),
                "the checkout is now fully refunded");
        assertEquals("ISSUED", store.compensationStatus(secondRequest, 55L));
    }

    @Test
    void aLedgerFailureLeavesRefundSucceededAndPendingForTheSweep() {
        long line = store.addLine(1L, 10L, 1, 1000L);
        store.couponOn(1L, 55L, true);
        coupons.failNext = true;

        long requestId = approveAndRefund(line, 1, "cmd-6");

        assertEquals("SUCCEEDED", store.status(requestId),
                "the refund outcome is independent of coupon compensation");
        assertEquals("PENDING", store.compensationStatus(requestId, 55L));
        assertEquals(1, coupons.calls.size());
        assertEquals(1, service.compensatePendingCoupons(100),
                "the sweep retries the pending intent");
        assertEquals("ISSUED", store.compensationStatus(requestId, 55L));
        assertEquals(9001L, store.replacementOf(requestId, 55L));
        assertEquals(2, coupons.calls.size());
    }

    @Test
    void aReplayedRefundDoesNotCompensateTwice() {
        long line = store.addLine(1L, 10L, 1, 1000L);
        store.couponOn(1L, 55L, true);
        long requestId = approveAndRefund(line, 1, "cmd-7");

        service.executeRefund(requestId, 1L);

        assertEquals(1, coupons.calls.size(), "a succeeded refund is terminal");
    }

    private long approveAndRefund(long lineId, int quantity, String key) {
        long requestId = service.requestAfterSale(BUYER, lineId, quantity, "damaged", key);
        service.merchantDecision(SHOP_ACTOR, requestId, AfterSaleDecision.APPROVE, 0L);
        service.executeRefund(requestId, 1L);
        return requestId;
    }

    static final class Coupons implements CouponPort {
        record Call(long refundId, String operationId, long couponId, boolean allowed) {
        }

        final List<Call> calls = new ArrayList<>();
        boolean failNext;
        long nextReplacement = 9001L;

        @Override
        public long quote(String subjectId, List<Long> couponIds) {
            return 0L;
        }

        @Override
        public void reserve(String subjectId, long checkoutId, List<Long> couponIds,
                String operationId) {
        }

        @Override
        public void commit(long checkoutId, String operationId) {
        }

        @Override
        public void release(long checkoutId, String operationId) {
        }

        @Override
        public long compensateRefund(long refundId, String operationId, long couponId,
                boolean replacementAllowed) {
            calls.add(new Call(refundId, operationId, couponId, replacementAllowed));
            if (failNext) {
                failNext = false;
                throw new IllegalStateException("coupon ledger unavailable");
            }
            return replacementAllowed ? nextReplacement++ : 0L;
        }
    }

    static final class Store implements AfterSaleRepository, PaidLinePort {
        private final Map<Long, Line> lines = new LinkedHashMap<>();
        private final Map<Long, Request> requests = new LinkedHashMap<>();
        private final Map<Long, Integer> refunded = new LinkedHashMap<>();
        private final Map<Long, List<CheckoutCoupon>> coupons = new LinkedHashMap<>();
        private final Map<String, Compensation> compensations = new LinkedHashMap<>();
        private final Map<String, Long> keys = new LinkedHashMap<>();
        private long nextLine = 1L;
        private long nextRequest = 1L;

        long addLine(long checkoutId, long productId, int quantity, long paidCents) {
            long id = nextLine++;
            lines.put(id, new Line(id, BUYER, SHOP, quantity, paidCents, "PAID", null, 0L,
                    checkoutId, 7L, (int) id, productId));
            refunded.put(id, 0);
            return id;
        }

        void couponOn(long checkoutId, long couponId, boolean compensable) {
            coupons.computeIfAbsent(checkoutId, k -> new ArrayList<>())
                    .add(new CheckoutCoupon(couponId, compensable));
        }

        String status(long requestId) {
            return requests.get(requestId).status();
        }

        String compensationStatus(long refundId, long couponId) {
            return compensations.get(refundId + "|" + couponId).status;
        }

        Long replacementOf(long refundId, long couponId) {
            return compensations.get(refundId + "|" + couponId).replacementId;
        }

        @Override
        public Optional<Line> findLine(long lineId) {
            return Optional.ofNullable(lines.get(lineId));
        }

        @Override
        public long reserveAndCreate(long lineId, String subjectId, long shopId, int quantity,
                String reason, String commandKey, int unitOffset, long refundCents) {
            Long replay = keys.get(subjectId + "|" + commandKey);
            if (replay != null) {
                return replay;
            }
            long id = nextRequest++;
            requests.put(id, new Request(id, lineId, subjectId, shopId, quantity, reason,
                    refundCents, "REQUESTED", 0L, 0L, 1L));
            keys.put(subjectId + "|" + commandKey, id);
            return id;
        }

        @Override
        public Optional<Request> find(long requestId) {
            return Optional.ofNullable(requests.get(requestId));
        }

        @Override
        public void save(Request request) {
            requests.put(request.requestId(), request);
        }

        @Override
        public void saveRejecting(Request request) {
            requests.put(request.requestId(), request);
        }

        @Override
        public int reservedQuantity(long lineId) {
            return 0;
        }

        @Override
        public int refundedQuantity(long lineId) {
            return refunded.getOrDefault(lineId, 0);
        }

        @Override
        public void recordRefunded(long lineId, int quantity) {
            refunded.merge(lineId, quantity, Integer::sum);
        }

        @Override
        public void recordReversed(long requestId, long reversedCents) {
        }

        @Override
        public List<CheckoutCoupon> checkoutCoupons(long checkoutId) {
            return coupons.getOrDefault(checkoutId, List.of());
        }

        @Override
        public boolean checkoutFullyRefunded(long checkoutId) {
            return lines.values().stream()
                    .filter(line -> line.checkoutId() == checkoutId)
                    .allMatch(line -> refunded.getOrDefault(line.lineId(), 0) >= line.quantity());
        }

        private static String key(long refundId, long couponId) {
            return refundId + "|" + couponId;
        }

        @Override
        public void recordCouponCompensation(long refundId, long checkoutId, long couponId,
                boolean frozenCompensable, boolean fullRefund, String status,
                Long replacementCouponId, String detail) {
            compensations.putIfAbsent(key(refundId, couponId), new Compensation(refundId,
                    checkoutId, couponId, frozenCompensable, fullRefund, status,
                    replacementCouponId));
        }

        @Override
        public void updateCouponCompensation(long refundId, long couponId, String status,
                Long replacementCouponId, String detail) {
            Compensation current = compensations.get(key(refundId, couponId));
            compensations.put(key(refundId, couponId), new Compensation(current.refundId,
                    current.checkoutId, current.couponId, current.frozenCompensable,
                    current.fullRefund, status, replacementCouponId));
        }

        @Override
        public List<CouponCompensationIntent> pendingCouponCompensationsFor(long refundId) {
            return pending().stream().filter(i -> i.refundId() == refundId).toList();
        }

        @Override
        public List<CouponCompensationIntent> pendingCouponCompensations(int limit) {
            return pending().stream().limit(limit).toList();
        }

        private List<CouponCompensationIntent> pending() {
            return compensations.values().stream()
                    .filter(c -> "PENDING".equals(c.status))
                    .map(c -> new CouponCompensationIntent(c.refundId, c.checkoutId, c.couponId,
                            c.frozenCompensable, c.fullRefund))
                    .toList();
        }

        record Compensation(long refundId, long checkoutId, long couponId,
                boolean frozenCompensable, boolean fullRefund, String status, Long replacementId) {
        }
    }

    static final class NoBilling implements BillingPort {
        @Override
        public CreditOutcome credit(long tenantId, long amountCents,
                com.frostloom.market.trade.fulfillment.FulfillmentRef ref) {
            throw new UnsupportedOperationException();
        }

        @Override
        public SubscriptionOutcome activateSubscription(long tenantId, long planId,
                com.frostloom.market.trade.fulfillment.FulfillmentRef ref) {
            throw new UnsupportedOperationException();
        }

        @Override
        public RefundOutcome refund(long tenantId, long amountCents, String refundRef) {
            throw new UnsupportedOperationException();
        }

        @Override
        public CancellationOutcome cancelSubscription(long tenantId, String cancelRef) {
            throw new UnsupportedOperationException();
        }
    }
}
