package com.frostloom.market.trade.messaging.outbox;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.payment.DeadlineWorker;
import com.frostloom.market.trade.payment.DeadlineTaskRepository;
import com.frostloom.market.trade.payment.PaymentService;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The outbox relay and the deadline sweep.
 *
 * <p>These are the two places where "the message was sent" is not the same as
 * "the work was done". The relay must keep a row pending when a send is
 * ambiguous, and the sweep must close a due order even when no delay message
 * ever arrived.
 *
 * <p>Each test names the production change that would make it fail.
 */
class OutboxRelayTest {

    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-12-06T10:00:00Z"), ZoneOffset.UTC);
    /** After the 15-minute payment window that {@code beginPayment} opens at {@link #CLOCK}. */
    private static final Clock AFTER_THE_WINDOW =
            Clock.fixed(Instant.parse("2026-12-06T10:20:00Z"), ZoneOffset.UTC);

    private final InMemoryOutboxStore outbox = new InMemoryOutboxStore();
    private final FlakySender sender = new FlakySender();
    private final OutboxRelay relay = new OutboxRelay(outbox, sender);

    /**
     * Fails if a successful send leaves the row pending. The row is retired by
     * the acknowledgement, not by the attempt.
     */
    @Test
    void anAcknowledgedSendRetiresItsRow() {
        outbox.enqueue(OutboxPublisher.fulfilmentDue(1L));

        assertEquals(1, relay.sweep(10));
        assertEquals(0, outbox.pending(10).size(), "an acknowledged event must not be sent again");
    }

    /**
     * Fails if an ambiguous send is treated as delivered. A timeout after the
     * broker stored the message is indistinguishable from a timeout before it
     * did; the row must stay pending so the same id is re-sent.
     */
    @Test
    void anAmbiguousSendLeavesTheRowPendingWithTheSameId() {
        outbox.enqueue(OutboxPublisher.fulfilmentDue(2L));
        sender.failOnce = true;

        assertEquals(0, relay.sweep(10), "an unknown outcome is not an acknowledgement");
        List<OutboxEvent> pending = outbox.pending(10);
        assertEquals(1, pending.size(), "the row must stay pending");
        assertEquals(OutboxPublisher.eventId("FULFILLMENT_DUE", "trade:2"), pending.get(0).eventId(),
                "the retry must carry the same id");

        assertEquals(1, relay.sweep(10), "the retry succeeds");
        assertEquals(0, outbox.pending(10).size());
    }

    /**
     * Fails if one stuck event blocks the rest of the sweep. A poison event
     * must not starve the events behind it.
     */
    @Test
    void oneStuckEventDoesNotBlockTheOthers() {
        outbox.enqueue(OutboxPublisher.fulfilmentDue(3L));
        outbox.enqueue(OutboxPublisher.fulfilmentDue(4L));
        sender.failFor = 3L;

        assertEquals(1, relay.sweep(10), "the event behind the stuck one must still be sent");
        List<OutboxEvent> stillPending = outbox.pending(10);
        assertEquals(1, stillPending.size(), "only the stuck event remains pending");
        assertEquals(3L, stillPending.get(0).aggregateId(), "the stuck event is the one that stays");
    }

    /**
     * Fails if the sweep ignores due time or status. A deadline whose moment
     * has passed closes its order with no delay message at all — the row is the
     * authority.
     */
    @Test
    void theSweepClosesADueOrderWithoutADelayMessage() {
        InMemoryDeadlines deadlines = new InMemoryDeadlines();
        InMemoryCheckouts checkouts = new InMemoryCheckouts();
        InMemoryPayments payments = new InMemoryPayments();
        PaymentService service = new PaymentService(payments, checkouts, outbox, deadlines, Runnable::run, CLOCK);
        long checkoutId = checkouts.open(6279L);
        service.beginPayment(checkoutId, "subject-1", new com.frostloom.market.catalog.Money(6279L), 3L, "pay-1");

        DeadlineWorker worker = new DeadlineWorker(deadlines, service, AFTER_THE_WINDOW);
        assertEquals(1, worker.sweep(), "the due task must be found and processed");

        assertEquals("CLOSED", checkouts.checkoutStatus(checkoutId),
                "a due deadline must close the order even with no wake-up");
    }

    /**
     * Fails if the sweep processes a task that is not yet due. Closing early
     * would take an order away from a buyer who still has time to pay.
     */
    @Test
    void theSweepLeavesAFutureDeadlineAlone() {
        InMemoryDeadlines deadlines = new InMemoryDeadlines();
        InMemoryCheckouts checkouts = new InMemoryCheckouts();
        InMemoryPayments payments = new InMemoryPayments();
        PaymentService service = new PaymentService(payments, checkouts, outbox, deadlines, Runnable::run, CLOCK);
        long checkoutId = checkouts.open(6279L);
        service.beginPayment(checkoutId, "subject-1", new com.frostloom.market.catalog.Money(6279L), 3L, "pay-1");

        DeadlineWorker worker = new DeadlineWorker(deadlines, service,
                Clock.fixed(Instant.parse("2026-12-06T09:59:00Z"), ZoneOffset.UTC));
        assertEquals(0, worker.sweep());

        assertEquals("PENDING_PAYMENT", checkouts.checkoutStatus(checkoutId));
    }

    /**
     * Fails if a poison task stops the sweep. The worker must continue past it
     * and the failure must be recorded on the row.
     */
    @Test
    void theSweepIsolatesAPoisonTaskAndContinues() {
        InMemoryDeadlines deadlines = new InMemoryDeadlines();
        InMemoryCheckouts checkouts = new InMemoryCheckouts();
        InMemoryPayments payments = new InMemoryPayments();
        PaymentService service = new PaymentService(payments, checkouts, outbox, deadlines, Runnable::run, CLOCK);
        long poisoned = checkouts.open(1000L);
        long healthy = checkouts.open(2000L);
        service.beginPayment(poisoned, "subject-1", new com.frostloom.market.catalog.Money(1000L), 3L, "p1");
        service.beginPayment(healthy, "subject-1", new com.frostloom.market.catalog.Money(2000L), 3L, "p2");
        deadlines.poisonFor(poisoned);

        DeadlineWorker worker = new DeadlineWorker(deadlines, service, AFTER_THE_WINDOW);
        worker.sweep();

        assertEquals("CLOSED", checkouts.checkoutStatus(healthy), "the healthy task must still be processed");
        assertEquals("PENDING", deadlines.statusFor(poisoned), "the poison task is still being retried");
        assertTrue(deadlines.attemptsFor(poisoned) > 0, "the poison attempt must be recorded");
    }

    // ---- fakes ----

    static final class InMemoryOutboxStore implements OutboxStore, com.frostloom.market.trade.payment.OutboxRepository {
        private final Map<String, OutboxEvent> rows = new HashMap<>();

        @Override
        public void enqueue(OutboxEvent event) {
            rows.put(event.eventId(), event.withStatus("PENDING"));
        }

        @Override
        public int countByAggregate(long aggregateId) {
            return (int) rows.values().stream().filter(e -> e.aggregateId() == aggregateId).count();
        }

        @Override
        public int countByType(String eventType) {
            return (int) rows.values().stream().filter(e -> e.eventType().equals(eventType)).count();
        }

        @Override
        public List<OutboxEvent> pending(int limit) {
            return rows.values().stream()
                    .filter(e -> "PENDING".equals(e.status()))
                    .sorted(Comparator.comparingLong(e -> e.aggregateId()))
                    .limit(limit)
                    .toList();
        }

        @Override
        public void markSent(String eventId) {
            rows.computeIfPresent(eventId, (id, e) -> e.withStatus("SENT"));
        }

        @Override
        public void recordAttempt(String eventId) {
            // The row stays PENDING; the attempt count is not what decides.
        }
    }

    static final class FlakySender implements EventSender {
        boolean failOnce;
        Long failFor;

        @Override
        public void send(OutboxEvent event) throws SendUnknownException {
            if (failFor != null && failFor == event.aggregateId()) {
                throw new SendUnknownException("stuck event " + event.eventId(), null);
            }
            if (failOnce) {
                failOnce = false;
                throw new SendUnknownException("timeout on " + event.eventId(), null);
            }
        }
    }

    static final class InMemoryPayments implements com.frostloom.market.trade.payment.PaymentRepository {
        private final Map<Long, com.frostloom.market.trade.payment.PaymentAttempt> attempts = new HashMap<>();
        private final Map<String, Long> byIdem = new HashMap<>();
        private long next = 1;

        @Override
        public Optional<com.frostloom.market.trade.payment.PaymentAttempt> findByIdemKey(
                String subjectId, String idemKey) {
            Long id = byIdem.get(subjectId + "|" + idemKey);
            return id == null ? Optional.empty() : Optional.ofNullable(attempts.get(id));
        }

        @Override
        public Optional<com.frostloom.market.trade.payment.PaymentAttempt> findAttempt(long tradeId) {
            return Optional.ofNullable(attempts.get(tradeId));
        }

        @Override
        public com.frostloom.market.trade.payment.PaymentAttempt save(
                com.frostloom.market.trade.payment.PaymentAttempt attempt, String subjectId, String idemKey) {
            com.frostloom.market.trade.payment.PaymentAttempt stored = attempt.tradeId() == 0
                    ? new com.frostloom.market.trade.payment.PaymentAttempt(next++, attempt.checkoutId(),
                            attempt.subjectId(), attempt.amountCents(), attempt.quoteVersion(),
                            attempt.provider(), attempt.status(), attempt.version())
                    : attempt;
            attempts.put(stored.tradeId(), stored);
            byIdem.put(subjectId + "|" + idemKey, stored.tradeId());
            return stored;
        }

        @Override
        public int countSettled(long tradeId) {
            return 0;
        }

        @Override
        public String attemptStatus(long tradeId) {
            return attempts.containsKey(tradeId) ? attempts.get(tradeId).status() : null;
        }
    }

    static final class InMemoryCheckouts implements com.frostloom.market.trade.payment.CheckoutPort {
        private final Map<Long, String> statuses = new HashMap<>();
        private final Map<Long, Long> payable = new HashMap<>();
        private long next = 1;

        long open(long amount) {
            long id = next++;
            statuses.put(id, "PENDING_PAYMENT");
            payable.put(id, amount);
            return id;
        }

        @Override
        public String ownerSubjectId(long checkoutId) {
            return "subject-1";
        }

        @Override
        public long quoteVersion(long checkoutId) {
            return 3L;
        }

        @Override
        public long payableCents(long checkoutId) {
            return payable.get(checkoutId);
        }

        @Override
        public String checkoutStatus(long checkoutId) {
            return statuses.get(checkoutId);
        }

        @Override
        public void markPaid(long checkoutId) {
            statuses.put(checkoutId, "PAID");
        }

        @Override
        public String confirmOperation(long checkoutId) {
            return "confirm-1";
        }

        @Override
        public void scheduleFulfillment(long checkoutId) {
            // The scheduling rule has its own test; these tests are about payment.
        }

        @Override
        public void commitStock(long checkoutId) {
            // The stock rule has its own test; these tests are about the relay.
        }

        @Override
        public void releaseStock(long checkoutId) {
        }

        @Override
        public void markClosed(long checkoutId) {
            statuses.put(checkoutId, "CLOSED");
        }
    }

    static final class InMemoryDeadlines implements DeadlineTaskRepository {
        private final Map<Long, Task> tasks = new HashMap<>();
        private final Map<Long, Long> checkoutToTask = new HashMap<>();
        private final Map<Long, Boolean> poison = new HashMap<>();
        private long next = 1;

        @Override
        public long create(long checkoutId, Instant dueAt) {
            Long existing = checkoutToTask.get(checkoutId);
            if (existing != null) {
                return existing;
            }
            long id = next++;
            tasks.put(id, new Task(id, checkoutId, dueAt, "PENDING", 1L, 0, false));
            checkoutToTask.put(checkoutId, id);
            return id;
        }

        @Override
        public Optional<Task> findTask(long taskId) {
            return Optional.ofNullable(tasks.get(taskId));
        }

        @Override
        public void save(Task task) {
            tasks.put(task.taskId(), task);
        }

        @Override
        public List<Task> dueBefore(Instant now) {
            return tasks.values().stream()
                    .filter(t -> "PENDING".equals(t.status()))
                    .filter(t -> !t.dueAt().isAfter(now))
                    .toList();
        }

        void poisonFor(long checkoutId) {
            long taskId = checkoutToTask.get(checkoutId);
            Task task = tasks.get(taskId);
            tasks.put(taskId, new Task(task.taskId(), task.checkoutId(), task.dueAt(), task.status(),
                    task.generation(), task.attempts(), true));
        }

        String statusFor(long checkoutId) {
            return tasks.get(checkoutToTask.get(checkoutId)).status();
        }

        int attemptsFor(long checkoutId) {
            return tasks.get(checkoutToTask.get(checkoutId)).attempts();
        }
    }
}
