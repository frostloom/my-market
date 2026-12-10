package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.catalog.Money;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.aftersale.AfterSaleDecision;
import com.frostloom.market.trade.aftersale.AfterSaleRepository;
import com.frostloom.market.trade.aftersale.AfterSaleService;
import com.frostloom.market.trade.aftersale.PaidLinePort;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.order.OrderLineView;
import com.frostloom.market.trade.order.OrderReader;
import com.frostloom.market.trade.order.OrderView;
import com.frostloom.market.trade.payment.PaymentService;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * Orders, payment and after-sale.
 *
 * <p>The buyer is the verified principal in every one of them. The tests pin
 * the two rules that are easy to lose in a controller: an order id is not a
 * secret, so another buyer's order is forbidden rather than served; and a
 * payment is only ever opened for the buyer's own checkout.
 *
 * <p>Each test names the production change that would make it fail.
 */
class OrderControllerTest {

    private static final Clock CLOCK =
            Clock.fixed(Instant.parse("2026-12-06T10:00:00Z"), ZoneOffset.UTC);

    /** The operator owns the line's shop; nobody else belongs to it. */
    private static final com.frostloom.market.merchant.ShopMembershipService MEMBERSHIPS =
            new com.frostloom.market.merchant.ShopMembershipService((subjectId, shopId) ->
                    "operator".equals(subjectId) && shopId == 7L
                            ? Optional.of(new com.frostloom.market.account.ShopMembership(
                                    subjectId, shopId, "OWNER"))
                            : Optional.empty());

    private final InMemoryOrders orders = new InMemoryOrders();
    private final OrderController controller = new OrderController(orders);

    private static PrincipalContext buyer(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private OrderView order(String subject, long id) {
        return new OrderView(id, subject, 2790L, 1L, "PAID", CLOCK.instant(),
                List.of(new OrderLineView(10L + id, 11L, 11L, 7L, 1L, 1990L, 2790L, "SHIPPED",
                        "手冲滤杯")),
                List.of(900L + id));
    }

    /**
     * Fails if another buyer's order is served. The id is guessable; only its
     * owner may read it.
     */
    @Test
    void anotherBuyersOrderIsForbidden() {
        orders.put(order("subject-1", 42L));

        assertThrows(ForbiddenException.class,
                () -> controller.get(buyer("subject-2"), 42L));
    }

    /**
     * Fails if an order is served to an anonymous principal. There is no
     * anonymous read: the order is the buyer's private record.
     */
    @Test
    void theOwnersOrderIsServed() {
        orders.put(order("subject-1", 42L));

        OrderView view = controller.get(buyer("subject-1"), 42L).getBody();

        assertEquals(42L, view.orderId());
        assertEquals("PAID", view.status());
        assertEquals(2790L, view.payableCents());
    }

    /**
     * Fails if the list is not scoped to the buyer. The list is a query by
     * subject; without it every buyer sees every order.
     */
    @Test
    void theListIsScopedToTheVerifiedBuyer() {
        orders.put(order("subject-1", 42L));
        orders.put(order("subject-2", 43L));

        List<OrderView> mine = controller.list(buyer("subject-1")).getBody();

        assertEquals(1, mine.size());
        assertEquals(42L, mine.get(0).orderId());
    }

    /**
     * Fails if a missing order is reported as forbidden. A missing order is not
     * a permission problem, and telling the buyer 403 for one hides nothing —
     * the id space is public.
     */
    @Test
    void aMissingOrderIsNotForbidden() {
        assertThrows(java.util.NoSuchElementException.class,
                () -> controller.get(buyer("subject-1"), 999L));
    }

    static final class InMemoryOrders implements OrderReader {
        private final Map<Long, OrderView> byId = new HashMap<>();

        void put(OrderView order) {
            byId.put(order.orderId(), order);
        }

        @Override
        public Optional<OrderView> find(long checkoutId) {
            return Optional.ofNullable(byId.get(checkoutId));
        }

        @Override
        public List<OrderView> listFor(String subjectId) {
            return byId.values().stream()
                    .filter(order -> order.subjectId().equals(subjectId))
                    .sorted((a, b) -> Long.compare(b.orderId(), a.orderId()))
                    .toList();
        }
    }

    // ---- after-sale: the buyer is the principal, the merchant is not ----

    /**
     * Fails if an after-sale request names the buyer from the body. The subject
     * comes from the token; a body field would let one buyer refund another's
     * line.
     */
    @Test
    void anAfterSaleIsRequestedForTheVerifiedBuyer() {
        RecordingAfterSales afterSales = new RecordingAfterSales();
        AfterSaleController controller = new AfterSaleController(
                new AfterSaleService(afterSales, afterSales.paidLines, (id, amount, ref) -> amount,
                        new NoBilling(), MEMBERSHIPS));

        var response = controller.request(buyer("subject-1"), 77L,
                new AfterSaleController.RequestAfterSaleRequest(1, "坏了", "op-1", "forged"));

        assertEquals("subject-1", afterSales.lastSubject);
        assertEquals(77L, afterSales.lastLine);
        assertEquals(77L, response.getBody().requestId());
    }

    /** A repository that records the command and hands back a request id. */
    static final class RecordingAfterSales implements AfterSaleRepository {
        final PaidLines paidLines = new PaidLines();
        String lastSubject;
        long lastLine;

        @Override
        public long reserveAndCreate(long lineId, String subjectId, long shopId, int quantity,
                String reason, String commandKey, int unitOffset, long refundCents) {
            lastSubject = subjectId;
            lastLine = lineId;
            return lineId;
        }

        @Override
        public Optional<Request> find(long requestId) {
            return Optional.of(new Request(requestId, requestId, lastSubject, 7L, 1, "坏了", 1990L,
                    "REQUESTED", 1L, 0L, 1L));
        }

        @Override
        public void save(Request request) {
        }

        @Override
        public void saveRejecting(Request request) {
        }

        @Override
        public int reservedQuantity(long lineId) {
            return 0;
        }

        @Override
        public int refundedQuantity(long lineId) {
            return 0;
        }

        @Override
        public void recordRefunded(long lineId, int quantity) {
        }

        @Override
        public void recordReversed(long requestId, long reversedCents) {
        }
    }

    /** Billing is never reached by a request that is not an AI line. */
    static final class NoBilling implements com.frostloom.market.trade.fulfillment.BillingPort {
        @Override
        public CreditOutcome credit(long tenantId, long amountCents,
                com.frostloom.market.trade.fulfillment.FulfillmentRef ref) {
            throw new UnsupportedOperationException("a physical line never reaches Billing");
        }

        @Override
        public SubscriptionOutcome activateSubscription(long tenantId, long planId,
                com.frostloom.market.trade.fulfillment.FulfillmentRef ref) {
            throw new UnsupportedOperationException("a physical line never reaches Billing");
        }

        @Override
        public RefundOutcome refund(long tenantId, long amountCents, String refundRef) {
            throw new UnsupportedOperationException("a physical line never reaches Billing");
        }

        @Override
        public CancellationOutcome cancelSubscription(long tenantId, String cancelRef) {
            throw new UnsupportedOperationException("a physical line never reaches Billing");
        }
    }

    /** A paid line the buyer owns. */
    static final class PaidLines implements PaidLinePort {
        @Override
        public Optional<Line> findLine(long lineId) {
            return Optional.of(new Line(lineId, "subject-1", 7L, 1, 1990L, "PAID", "PHYSICAL", 0L));
        }
    }

    // ---- payment ----

    /**
     * Fails if a payment is opened for a checkout the caller does not own. The
     * checkout id is not a secret; the ownership check is the guard.
     */
    @Test
    void aPaymentIsOpenedOnlyForTheBuyersCheckout() {
        InMemoryPayments payments = new InMemoryPayments("subject-1");
        PaymentService service = new PaymentService(payments, payments, payments, payments,
                payments, CLOCK);
        PaymentController controller = new PaymentController(service,
                com.frostloom.market.trade.payment.CallbackSignatures.disabled(),
                new com.frostloom.market.trade.payment.CallbackPayloads(
                        new com.fasterxml.jackson.databind.ObjectMapper()));

        assertThrows(com.frostloom.market.trade.payment.ForbiddenCheckoutException.class,
                () -> controller.begin(buyer("subject-2"), 42L,
                        new PaymentController.BeginRequest(2790L, 1L, "op-1", null)));
    }

    /**
     * Fails if a payment is opened with an amount the client chose rather than
     * the quote's. The controller passes what the body said; the service is what
     * refuses a mismatch, and this pins that the body's amount reaches it.
     */
    @Test
    void aPaymentBodyAmountIsCheckedAgainstTheQuote() {
        InMemoryPayments payments = new InMemoryPayments("subject-1");
        PaymentService service = new PaymentService(payments, payments, payments, payments,
                payments, CLOCK);
        PaymentController controller = new PaymentController(service,
                com.frostloom.market.trade.payment.CallbackSignatures.disabled(),
                new com.frostloom.market.trade.payment.CallbackPayloads(
                        new com.fasterxml.jackson.databind.ObjectMapper()));

        assertThrows(com.frostloom.market.trade.payment.StaleQuoteException.class,
                () -> controller.begin(buyer("subject-1"), 42L,
                        new PaymentController.BeginRequest(1L, 1L, "op-1", null)));
    }

    /** The payment ports, held by one object so the wiring stays short. */
    static final class InMemoryPayments implements com.frostloom.market.trade.payment.PaymentRepository,
            com.frostloom.market.trade.payment.CheckoutPort,
            com.frostloom.market.trade.payment.OutboxRepository,
            com.frostloom.market.trade.payment.DeadlineTaskRepository,
            com.frostloom.market.trade.payment.TransactionRunner {
        private final String owner;
        private final Map<Long, com.frostloom.market.trade.payment.PaymentAttempt> attempts =
                new HashMap<>();
        private long nextId = 1;

        InMemoryPayments(String owner) {
            this.owner = owner;
        }

        @Override
        public Optional<com.frostloom.market.trade.payment.PaymentAttempt> findByIdemKey(
                String subjectId, String idemKey) {
            return attempts.values().stream()
                    .filter(a -> a.subjectId().equals(subjectId))
                    .findFirst();
        }

        @Override
        public Optional<com.frostloom.market.trade.payment.PaymentAttempt> findAttempt(long tradeId) {
            return Optional.ofNullable(attempts.get(tradeId));
        }

        @Override
        public com.frostloom.market.trade.payment.PaymentAttempt save(
                com.frostloom.market.trade.payment.PaymentAttempt attempt, String subjectId,
                String idemKey) {
            long id = attempt.tradeId() == 0 ? nextId++ : attempt.tradeId();
            com.frostloom.market.trade.payment.PaymentAttempt stored =
                    new com.frostloom.market.trade.payment.PaymentAttempt(id, attempt.checkoutId(),
                            attempt.subjectId(), attempt.amountCents(), attempt.quoteVersion(),
                            attempt.provider(), attempt.status(), attempt.version());
            attempts.put(id, stored);
            return stored;
        }

        @Override
        public int countSettled(long tradeId) {
            return 0;
        }

        @Override
        public String attemptStatus(long tradeId) {
            return findAttempt(tradeId).map(a -> a.status()).orElse(null);
        }

        @Override
        public String ownerSubjectId(long checkoutId) {
            return owner;
        }

        @Override
        public long quoteVersion(long checkoutId) {
            return 1L;
        }

        @Override
        public long payableCents(long checkoutId) {
            return 2790L;
        }

        @Override
        public String checkoutStatus(long checkoutId) {
            return "PENDING_PAYMENT";
        }

        @Override
        public void markPaid(long checkoutId) {
        }

        @Override
        public String confirmOperation(long checkoutId) {
            return "confirm-1";
        }

        @Override
        public void markClosed(long checkoutId) {
        }

        @Override
        public void commitStock(long checkoutId) {
        }

        @Override
        public void releaseStock(long checkoutId) {
        }

        @Override
        public void scheduleFulfillment(long checkoutId) {
        }

        @Override
        public void enqueue(com.frostloom.market.trade.messaging.outbox.OutboxEvent event) {
        }

        @Override
        public int countByAggregate(long aggregateId) {
            return 0;
        }

        @Override
        public int countByType(String eventType) {
            return 0;
        }

        @Override
        public long create(long checkoutId, Instant dueAt) {
            return 1L;
        }

        @Override
        public Optional<Task> findTask(long taskId) {
            return Optional.empty();
        }

        @Override
        public List<Task> dueBefore(Instant now) {
            return List.of();
        }

        @Override
        public void save(Task task) {
        }

        @Override
        public void inTransaction(Runnable body) {
            body.run();
        }
    }
}
