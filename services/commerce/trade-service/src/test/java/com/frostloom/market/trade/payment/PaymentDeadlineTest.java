package com.frostloom.market.trade.payment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertSame;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.catalog.Money;
import com.frostloom.market.trade.checkout.CouponPort;
import com.frostloom.market.trade.checkout.CouponSettlement;
import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import com.frostloom.market.trade.messaging.outbox.OutboxPublisher;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import org.junit.jupiter.api.Test;

/**
 * Payment, the durable outbox and order deadlines.
 *
 * <p>The rules this class pins down are the ones a provider callback can break
 * under load: a duplicate callback must settle once, a wrong amount must not
 * settle at all, and a payment that lands after the order was closed must be
 * recorded as such rather than silently resurrecting the order or vanishing.
 *
 * <p>Each test names the production change that would make it fail.
 */
class PaymentDeadlineTest {

    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-12-06T10:00:00Z"), ZoneOffset.UTC);
    private static final long CHECKOUT = 5001L;
    private static final long QUOTE_VERSION = 3L;
    private static final long PAYABLE = 6279L;

    private final InMemoryPayments payments = new InMemoryPayments();
    private final InMemoryCheckouts checkouts = new InMemoryCheckouts(CHECKOUT, QUOTE_VERSION, PAYABLE);
    private final InMemoryOutbox outbox = new InMemoryOutbox();
    private final InMemoryDeadlines deadlines = new InMemoryDeadlines();
    /** A transaction that really rolls back the in-memory fakes. */
    private final TransactionRunner transactions = new TransactionRunner() {
        @Override
        public void inTransaction(Runnable body) {
            Map<Long, PaymentAttempt> paymentSnapshot = payments.snapshot();
            String checkoutSnapshot = checkouts.snapshot();
            List<OutboxEvent> outboxSnapshot = outbox.snapshot();
            try {
                body.run();
            } catch (RuntimeException failure) {
                payments.restore(paymentSnapshot);
                checkouts.restore(checkoutSnapshot);
                outbox.restore(outboxSnapshot);
                throw failure;
            }
        }
    };

    /** Records what the checkout's terminal state does to its coupons. */
    private final CouponPort coupons = new CouponPort() {
        @Override
        public long quote(String subjectId, List<Long> couponIds) {
            return 0;
        }

        @Override
        public void reserve(String subjectId, long checkoutId, List<Long> couponIds,
                String operationId) {
        }

        @Override
        public void commit(long checkoutId, String operationId) {
            checkouts.couponCommands.add("commit:" + checkoutId + ":" + operationId);
        }

        @Override
        public void release(long checkoutId, String operationId) {
            checkouts.couponCommands.add("release:" + checkoutId + ":" + operationId);
        }
    };

    private final PaymentService service = new PaymentService(payments, checkouts, outbox,
            deadlines, transactions, CLOCK, new CouponSettlement(coupons));

    @Test
    void beginPaymentWithChannelReusesTheStoredAttemptAndSkipsASettledAttempt() {
        List<String> calls = new ArrayList<>();
        PaymentChannel channel = (tradeId, amountCents, ref) -> {
            calls.add(tradeId + ":" + amountCents + ":" + ref);
            return new PaymentChannel.Instruction("mock", "T-" + tradeId,
                    "mock://pay/" + tradeId);
        };
        PaymentService withChannel = new PaymentService(payments, checkouts, outbox, deadlines,
                transactions, CLOCK, new CouponSettlement(coupons), channel);

        PaymentService.StartedPayment first = withChannel.beginPaymentWithChannel(CHECKOUT,
                "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        PaymentService.StartedPayment replay = withChannel.beginPaymentWithChannel(CHECKOUT,
                "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");

        assertEquals(first.tradeId(), replay.tradeId());
        assertEquals(first.instruction(), replay.instruction());
        String expected = first.tradeId() + ":" + PAYABLE + ":payment:" + first.tradeId();
        assertEquals(List.of(expected, expected), calls);

        withChannel.handleCallback("mock", first.tradeId(), new Money(PAYABLE), "SUCCESS");
        PaymentService.StartedPayment settled = withChannel.beginPaymentWithChannel(CHECKOUT,
                "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        assertEquals(PaymentChannel.Instruction.none(), settled.instruction());
        assertEquals(2, calls.size());
    }

    @Test
    void cancellingAnUnpaidOrderClosesItAndReleasesStockAndCoupons() {
        service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");

        service.cancelUnpaid(CHECKOUT, "subject-1");

        assertEquals("CLOSED", checkouts.checkoutStatus(CHECKOUT));
        assertTrue(checkouts.stockReleased, "the stock hold was not released");
        assertEquals(List.of("release:" + CHECKOUT + ":confirm-1"), checkouts.couponCommands);

        service.cancelUnpaid(CHECKOUT, "subject-1");
        assertEquals(1, checkouts.couponCommands.size(),
                "a repeated cancel must not release the coupons twice");
    }

    @Test
    void onlyTheOwnerCanCancelAnUnpaidOrder() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE),
                QUOTE_VERSION, "pay-1");

        assertThrows(ForbiddenCheckoutException.class,
                () -> service.cancelUnpaid(CHECKOUT, "stranger-1"));
        assertEquals("PENDING_PAYMENT", checkouts.checkoutStatus(CHECKOUT));

        service.handleCallback("mock", tradeId, new Money(PAYABLE), "SUCCESS");
        assertThrows(IllegalStateException.class,
                () -> service.cancelUnpaid(CHECKOUT, "subject-1"));
    }

    /**
     * Fails if a settled payment leaves the checkout's coupons locked. The
     * order paid with them, so the ledger must redeem the lock under the same
     * command the confirm used; a lock that outlives payment is never spendable
     * and never redeemed.
     */
    @Test
    void aSettledPaymentCommitsTheCheckoutsCoupons() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE),
                QUOTE_VERSION, "pay-1");

        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");

        assertEquals(List.of("commit:" + CHECKOUT + ":confirm-1"), checkouts.couponCommands,
                "settlement redeems the coupons under the confirm command");
    }

    /**
     * Fails if closing an unpaid order leaves its coupons locked. Nothing was
     * bought, so the buyer must be able to spend the coupon again.
     */
    @Test
    void aClosedCheckoutReleasesTheCoupons() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE),
                QUOTE_VERSION, "pay-1");
        // The deadline closes an unpaid order.
        long taskId = deadlines.forCheckout(CHECKOUT).orElseThrow().taskId();
        service.processDeadline(taskId, deadlines.forCheckout(CHECKOUT).orElseThrow().generation());

        assertEquals(List.of("release:" + CHECKOUT + ":confirm-1"), checkouts.couponCommands,
                "a closed order gives its coupons back");
    }

    /**
     * The bound Review Focus case: a provider retry must settle and enqueue the
     * fulfilment task exactly once.
     *
     * <p>Providers retry. A second success callback that settled again would
     * charge the buyer twice in the ledger and enqueue two fulfilment tasks,
     * which then race to ship the same order.
     */
    @Test
    void duplicateCallbackSettlesOnce() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");

        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");
        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");

        assertEquals(1, payments.countSettled(tradeId), "the payment must settle exactly once");
        assertEquals(1, outbox.countByAggregate(tradeId),
                "the fulfilment task must be enqueued exactly once");
        assertEquals("PAID", checkouts.checkoutStatus(CHECKOUT));
    }

    /**
     * Fails if the callback amount is trusted. A callback claiming a different
     * amount is either an attack or a provider bug; settling it would sell the
     * order at a price the buyer never agreed to.
     */
    @Test
    void callbackWithTheWrongAmountIsRefused() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");

        assertThrows(AmountMismatchException.class,
                () -> service.handleCallback("alipay", tradeId, new Money(1L), "SUCCESS"));
        assertEquals(0, payments.countSettled(tradeId));
        assertEquals(0, outbox.countByAggregate(tradeId));
        assertEquals("PENDING_PAYMENT", checkouts.checkoutStatus(CHECKOUT));
    }

    /**
     * Fails if a scheduling failure undoes the settlement. The money was
     * taken; the checkout is paid. A task that could not be written is a
     * retryable follow-up (the fulfilment event is durable), not a reason to
     * pretend the buyer never paid and let the deadline close the order.
     */
    @Test
    void aSchedulingFailureDoesNotRollBackTheSettlement() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION,
                "pay-1");
        checkouts.failScheduling = true;

        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");

        assertEquals(1, payments.countSettled(tradeId), "the payment is settled");
        assertEquals("PAID", checkouts.checkoutStatus(CHECKOUT), "the checkout is paid");
        assertEquals(1, outbox.countByAggregate(tradeId),
                "the fulfilment event is durable, so the task can be retried");
    }

    /**
     * Fails if any subject can open a payment attempt against another buyer's
     * checkout. The checkout id is a guessable number; the attempt must belong
     * to the subject the checkout belongs to.
     */
    @Test
    void beginPaymentRefusesAnotherBuyersCheckout() {
        assertThrows(ForbiddenCheckoutException.class,
                () -> service.beginPayment(CHECKOUT, "stranger-1", new Money(PAYABLE), QUOTE_VERSION,
                        "pay-1"));
        assertEquals(0, payments.count(), "no attempt is opened");
        assertEquals(0, outbox.count(), "no task is enqueued");
    }

    /**
     * Fails if a stale quote is accepted. The quote version is what ties the
     * payment to the price the buyer saw; paying against an older quote would
     * settle the order at a price the checkout has since replaced.
     */
    @Test
    void beginPaymentRefusesAStaleQuote() {
        assertThrows(StaleQuoteException.class,
                () -> service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION - 1, "pay-1"));
        assertThrows(StaleQuoteException.class,
                () -> service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE + 1), QUOTE_VERSION, "pay-2"));
    }

    /**
     * Fails if beginPayment is not idempotent: a retried "pay" button must
     * return the original attempt, not open a second one that could also settle.
     */
    @Test
    void beginPaymentIsIdempotentOnTheKey() {
        long first = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "same");
        long second = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "same");

        assertEquals(first, second, "a replay must return the original payment attempt");
        assertEquals(1, payments.count(), "a replay must not open a second attempt");
    }

    /**
     * Fails if a success that arrives after the deadline closed the order is
     * dropped. The money was taken; the order is closed; the only honest
     * outcome is to record it and enqueue a refund, not to pretend either did
     * not happen.
     */
    @Test
    void aSuccessAfterCloseIsRecordedAndRefunded() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        long taskId = deadlines.forCheckout(CHECKOUT).orElseThrow().taskId();
        service.processDeadline(taskId, deadlines.forCheckout(CHECKOUT).orElseThrow().generation());
        assertEquals("CLOSED", checkouts.checkoutStatus(CHECKOUT));

        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");

        assertEquals("SUCCEEDED", payments.attemptStatus(tradeId),
                "the attempt succeeded and stays terminal; the refund is a separate intent");
        assertEquals(1, outbox.countByType("REFUND_REQUIRED"),
                "a paid-after-close order needs a refund task");
        assertEquals(0, outbox.countByType("FULFILLMENT_DUE"),
                "a closed order must not be handed to fulfilment");
        assertEquals("CLOSED", checkouts.checkoutStatus(CHECKOUT), "the closed order must not be resurrected");
    }

    /**
     * Fails if a deadline closes an order that was already paid. The delayed
     * message is only a wake-up: MySQL's due-at and status decide, and a paid
     * order is not due.
     */
    @Test
    void aDeadlineDoesNotCloseAPaidOrder() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");
        long taskId = deadlines.forCheckout(CHECKOUT).orElseThrow().taskId();

        service.processDeadline(taskId, deadlines.forCheckout(CHECKOUT).orElseThrow().generation());

        assertEquals("PAID", checkouts.checkoutStatus(CHECKOUT), "a paid order must not be closed");
        assertEquals("DONE", deadlines.status(taskId), "the deadline task is finished, not failed");
    }

    /**
     * Fails if a worker whose lease was superseded can still close. Two workers
     * can wake for the same task after a crash; the generation is what makes
     * only the current lease holder act.
     */
    @Test
    void aStaleLeaseGenerationCannotAct() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        long taskId = deadlines.forCheckout(CHECKOUT).orElseThrow().taskId();
        long current = deadlines.forCheckout(CHECKOUT).orElseThrow().generation();
        deadlines.bumpGeneration(taskId);

        assertThrows(StaleLeaseException.class,
                () -> service.processDeadline(taskId, current),
                "the superseded lease must not act");
        assertEquals("PENDING_PAYMENT", checkouts.checkoutStatus(CHECKOUT), "a refused worker changes nothing");
        assertTrue(payments.countSettled(tradeId) == 0);
    }

    /**
     * Fails if a poison deadline is retried forever. A task that keeps throwing
     * must be isolated with its failure recorded, so it stops blocking the
     * queue and a human can look at it.
     */
    @Test
    void aPoisonDeadlineIsIsolatedAfterItsAttempts() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        long taskId = deadlines.forCheckout(CHECKOUT).orElseThrow().taskId();
        deadlines.poison(taskId);

        for (int attempt = 0; attempt < 5; attempt++) {
            try {
                service.processDeadline(taskId, deadlines.forCheckout(CHECKOUT).orElseThrow().generation());
            } catch (RuntimeException expected) {
                // The worker's own retry policy decides; the ledger only records.
            }
        }

        assertEquals("FAILED", deadlines.status(taskId), "a poison task must be isolated, not retried forever");
        assertTrue(deadlines.attempts(taskId) <= 5, "attempts are bounded");
        assertEquals("PENDING_PAYMENT", checkouts.checkoutStatus(CHECKOUT));
        assertTrue(payments.countSettled(tradeId) == 0);
    }

    /**
     * Fails if a later failure callback can undo a success. SUCCEEDED is
     * terminal: a provider that reports a failure after it already took the
     * money is contradicting itself, and the contradiction must be isolated,
     * not written over the charge.
     */
    @Test
    void aFailureAfterSuccessDoesNotUndoTheSettlement() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");

        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "FAILED");

        assertEquals("SUCCEEDED", payments.attemptStatus(tradeId),
                "a success is terminal and must not be overwritten by a later failure");
        assertEquals("PAID", checkouts.checkoutStatus(CHECKOUT));
    }

    /**
     * Fails if settlement and its fulfilment task are not one unit. If the
     * enqueue fails after the settlement was written, the buyer is charged for
     * an order nothing will ever ship.
     */
    @Test
    void aFailedEnqueueRollsBackTheSettlement() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        outbox.failNextEnqueue = true;

        assertThrows(RuntimeException.class,
                () -> service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS"));

        assertEquals("PENDING", payments.attemptStatus(tradeId),
                "a settlement whose fulfilment task could not be enqueued must roll back");
        assertEquals("PENDING_PAYMENT", checkouts.checkoutStatus(CHECKOUT));
    }

    /**
     * Fails if the outbox event id is random. A re-send after an ambiguous
     * broker response must carry the same id, or the consumer cannot deduplicate
     * and fulfils twice.
     */
    @Test
    void outboxEventIdsAreStableForTheSameLogicalEvent() {
        long tradeId = service.beginPayment(CHECKOUT, "subject-1", new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");

        String firstId = outbox.eventsFor(tradeId).get(0).eventId();
        // Re-enqueueing the same logical fulfilment must produce the same id.
        String secondId = OutboxPublisher.eventId("FULFILLMENT_DUE", "trade:" + tradeId);

        assertEquals(firstId, secondId, "the same logical event must carry the same id");
    }

    // ---- fakes ----

    static final class InMemoryPayments implements PaymentRepository {
        private final Map<Long, PaymentAttempt> byId = new HashMap<>();
        private final Map<String, Long> byIdem = new HashMap<>();
        private long nextId = 1;

        Map<Long, PaymentAttempt> snapshot() {
            return new HashMap<>(byId);
        }

        void restore(Map<Long, PaymentAttempt> snapshot) {
            byId.clear();
            byId.putAll(snapshot);
        }

        @Override
        public Optional<PaymentAttempt> findByIdemKey(String subjectId, String idemKey) {
            Long id = byIdem.get(subjectId + "|" + idemKey);
            return id == null ? Optional.empty() : Optional.ofNullable(byId.get(id));
        }

        @Override
        public Optional<PaymentAttempt> findAttempt(long tradeId) {
            return Optional.ofNullable(byId.get(tradeId));
        }

        @Override
        public PaymentAttempt save(PaymentAttempt attempt, String subjectId, String idemKey) {
            PaymentAttempt stored = attempt.tradeId() == 0
                    ? new PaymentAttempt(nextId++, attempt.checkoutId(), attempt.subjectId(),
                            attempt.amountCents(), attempt.quoteVersion(), attempt.provider(),
                            attempt.status(), attempt.version())
                    : attempt;
            byId.put(stored.tradeId(), stored);
            byIdem.put(subjectId + "|" + idemKey, stored.tradeId());
            return stored;
        }

        int count() {
            return byId.size();
        }

        @Override
        public int countSettled(long tradeId) {
            PaymentAttempt attempt = byId.get(tradeId);
            return attempt != null && "SUCCEEDED".equals(attempt.status()) ? 1 : 0;
        }

        @Override
        public String attemptStatus(long tradeId) {
            PaymentAttempt attempt = byId.get(tradeId);
            return attempt == null ? null : attempt.status();
        }
    }

    static final class InMemoryCheckouts implements CheckoutPort {
        private final long checkoutId;
        private final long quoteVersion;
        private final long payable;
        private String status = "PENDING_PAYMENT";
        boolean failScheduling;
        boolean stockReleased;
        private final String ownerSubjectId;
        private final String buyerSubjectId;

        InMemoryCheckouts(long checkoutId, long quoteVersion, long payable) {
            this(checkoutId, quoteVersion, payable, "subject-1");
        }

        InMemoryCheckouts(long checkoutId, long quoteVersion, long payable, String buyer) {
            this.checkoutId = checkoutId;
            this.quoteVersion = quoteVersion;
            this.payable = payable;
            this.ownerSubjectId = buyer;
            this.buyerSubjectId = buyer;
        }

        final List<String> couponCommands = new ArrayList<>();

        String snapshot() {
            return status;
        }

        void restore(String snapshot) {
            status = snapshot;
        }

        @Override
        public String ownerSubjectId(long checkoutId) {
            return ownerSubjectId;
        }

        @Override
        public long quoteVersion(long checkoutId) {
            return quoteVersion;
        }

        @Override
        public long payableCents(long checkoutId) {
            return payable;
        }

        @Override
        public void markPaid(long checkoutId) {
            status = "PAID";
        }

        @Override
        public String confirmOperation(long checkoutId) {
            return "confirm-1";
        }

        @Override
        public void scheduleFulfillment(long checkoutId) {
            if (failScheduling) {
                throw new IllegalStateException("the fulfilment scheduler is unavailable");
            }
        }

        @Override
        public void markClosed(long checkoutId) {
            status = "CLOSED";
        }

        @Override
        public void commitStock(long checkoutId) {
        }

        @Override
        public void releaseStock(long checkoutId) {
            stockReleased = true;
        }

        @Override
        public String checkoutStatus(long checkoutId) {
            return status;
        }
    }

    static final class InMemoryOutbox implements OutboxRepository {
        private final List<OutboxEvent> events = new ArrayList<>();
        boolean failNextEnqueue;

        @Override
        public void enqueue(OutboxEvent event) {
            if (failNextEnqueue) {
                failNextEnqueue = false;
                throw new IllegalStateException("the outbox is unavailable");
            }
            events.add(event);
        }

        List<OutboxEvent> snapshot() {
            return new ArrayList<>(events);
        }

        void restore(List<OutboxEvent> snapshot) {
            events.clear();
            events.addAll(snapshot);
        }

        int count() {
            return events.size();
        }

        @Override
        public int countByAggregate(long aggregateId) {
            return (int) events.stream().filter(e -> e.aggregateId() == aggregateId).count();
        }

        @Override
        public int countByType(String eventType) {
            return (int) events.stream().filter(e -> e.eventType().equals(eventType)).count();
        }

        List<OutboxEvent> eventsFor(long aggregateId) {
            return events.stream().filter(e -> e.aggregateId() == aggregateId).toList();
        }
    }

    static final class InMemoryDeadlines implements DeadlineTaskRepository {
        private final Map<Long, Task> tasks = new HashMap<>();
        private long nextId = 1;

        @Override
        public long create(long checkoutId, Instant dueAt) {
            long id = nextId++;
            tasks.put(id, new Task(id, checkoutId, dueAt, "PENDING", 1L, 0, false));
            return id;
        }

        Optional<Task> forCheckout(long checkoutId) {
            return tasks.values().stream().filter(t -> t.checkoutId() == checkoutId).findFirst();
        }

        void bumpGeneration(long taskId) {
            Task task = tasks.get(taskId);
            tasks.put(taskId, new Task(task.taskId(), task.checkoutId(), task.dueAt(), task.status(),
                    task.generation() + 1, task.attempts(), task.poisoned()));
        }

        void poison(long taskId) {
            Task task = tasks.get(taskId);
            tasks.put(taskId, new Task(task.taskId(), task.checkoutId(), task.dueAt(), task.status(),
                    task.generation(), task.attempts(), true));
        }

        @Override
        public Optional<Task> findTask(long taskId) {
            return Optional.ofNullable(tasks.get(taskId));
        }

        @Override
        public List<Task> dueBefore(Instant now) {
            return tasks.values().stream()
                    .filter(t -> "PENDING".equals(t.status()))
                    .filter(t -> !t.dueAt().isAfter(now))
                    .toList();
        }

        @Override
        public void save(Task task) {
            tasks.put(task.taskId(), task);
        }

        String status(long taskId) {
            return tasks.get(taskId).status();
        }

        int attempts(long taskId) {
            return tasks.get(taskId).attempts();
        }
    }
}
