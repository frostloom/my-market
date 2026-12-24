package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.time.Clock;
import java.time.Duration;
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
 * The fulfilment worker: a message is a hint, the row is the authority.
 *
 * <p>A wake-up shortens the wait; the sweep guarantees progress when no message
 * ever arrives. Either way the worker claims a unit with a lease before calling
 * out, so two instances cannot run the same external call, and a unit that
 * cannot be finished does not stop the ones behind it.
 *
 * <p>Each test names the production change that would make it fail.
 */
class FulfillmentWorkerTest {

    private static final long ORDER = 2001L;
    private static final long LINE = 3L;
    private static final long TENANT = 42L;

    private final LeasedTasks tasks = new LeasedTasks();
    private final FakeBilling billing = new FakeBilling();
    private final FakeShipments shipments = new FakeShipments();
    private final FulfillmentExecutor executor = new FulfillmentExecutor(tasks, billing, shipments);

    /** A fixed clock so the backoff arithmetic is observable. */
    private final MutableClock clock = new MutableClock(Instant.parse("2026-12-07T10:00:00Z"));

    private FulfillmentWorker worker(String id) {
        return new FulfillmentWorker(tasks, executor, id, Duration.ofSeconds(30),
                Duration.ofSeconds(30), 8, clock);
    }

    /** Fails if the sweep does not execute a due unit. */
    @Test
    void aDueUnitIsExecutedAndDelivered() {
        long taskId = tasks.add(aiCreditTask(5000L));

        int attempted = worker("worker-a").runOnce(10);

        assertEquals(1, attempted, "the due unit is attempted");
        assertEquals("DELIVERED", tasks.state(taskId));
        assertEquals(1, billing.countCredits(tasks.ref(taskId)), "exactly one grant");
    }

    /**
     * Fails if one bad unit stops the batch. A refusal is a deterministic answer
     * about that unit, and the ones behind it still have to run.
     */
    @Test
    void aPoisonUnitDoesNotStopTheBatch() {
        long poison = tasks.add(aiCreditTask(5000L));
        long healthy = tasks.add(aiCreditTask(7000L));
        billing.refuseForRef = tasks.ref(poison);

        int attempted = worker("worker-a").runOnce(10);

        assertEquals(2, attempted, "both units were attempted");
        assertEquals("FAILED", tasks.state(poison), "a definite refusal is terminal");
        assertEquals("DELIVERED", tasks.state(healthy), "the healthy unit behind it still ran");
    }

    /**
     * Fails if an unknown outcome is retried immediately. A dependency that
     * timed out is still down; a hot retry loop would hammer it and spin the
     * worker without ever letting it recover.
     */
    @Test
    void anUnknownOutcomeIsPutOnABackoffNotRetriedImmediately() {
        long taskId = tasks.add(aiCreditTask(5000L));
        billing.commitThenLoseTheResponse = true;

        worker("worker-a").runOnce(10);

        assertEquals("RESULT_UNKNOWN", tasks.state(taskId));
        assertTrue(tasks.leaseOwner(taskId) == null, "the lease is released for the next sweep");

        int immediate = worker("worker-a").runOnce(10);
        assertEquals(0, immediate, "a unit on backoff is not due yet");

        clock.advance(Duration.ofSeconds(31));
        assertEquals(1, worker("worker-a").runOnce(10), "it becomes due at the backoff moment");
    }

    /**
     * Fails if a unit is retried forever. A unit that keeps failing on an
     * unknown outcome must eventually become terminal, or it poisons every
     * sweep it is in.
     */
    @Test
    void aUnitThatNeverSucceedsBecomesTerminal() {
        long taskId = tasks.add(aiCreditTask(5000L));
        billing.alwaysUnknown = true;

        for (int i = 0; i < 10; i++) {
            worker("worker-a").runOnce(10);
            clock.advance(Duration.ofHours(2));
        }

        assertEquals("FAILED", tasks.state(taskId), "bounded retries end in a terminal state");
    }

    /**
     * Fails if a unit with no carrier is marked shipped or put on an unknown
     * outcome. Nothing left the warehouse, so the unit must stay READY and be
     * picked up once a carrier is configured.
     */
    @Test
    void withNoCarrierTheUnitStaysReady() {
        long taskId = tasks.add(physicalTask(2L));
        FulfillmentWorker noCarrier = new FulfillmentWorker(tasks,
                new FulfillmentExecutor(tasks, billing, PhysicalShipPort.unconfigured()),
                "worker-a", Duration.ofSeconds(30), Duration.ofSeconds(30), 8, clock);

        assertEquals(0, noCarrier.runOnce(10), "a unit with no carrier is not claimed");

        assertEquals("READY", tasks.state(taskId), "an unshippable unit is not shipped");
        assertTrue(tasks.leaseOwner(taskId) == null, "the lease is released");
        assertEquals(0, shipments.calls, "no shipment may be invented");
    }

    /**
     * Fails if a redelivered wake-up grants twice. The unit is terminal, so the
     * second sweep must not touch it.
     */
    @Test
    void aRedeliveredWakeUpDoesNotExecuteATerminalUnit() {
        long taskId = tasks.add(aiCreditTask(5000L));
        worker("worker-a").runOnce(10);

        worker("worker-a").runOnce(10);

        assertEquals(1, billing.countCredits(tasks.ref(taskId)), "one grant, not two");
    }

    /**
     * Fails if the claim is not honoured. Two instances can read the same due
     * row in the same instant — both see it open, so the row's due filter does
     * not keep them apart; only the conditional claim does. The fake is told to
     * hand this worker the row it read before the other instance claimed it.
     */
    @Test
    void aUnitClaimedBetweenReadAndExecuteIsNotExecutedTwice() {
        long taskId = tasks.add(aiCreditTask(5000L));
        FulfillmentTask readByBothWorkers = tasks.find(taskId).orElseThrow();
        Instant now = clock.instant();
        assertTrue(tasks.claim(taskId, "worker-other", now, now.plusSeconds(30)),
                "the other instance claimed it after both read the same row");
        tasks.dueAsReadBeforeTheClaim = List.of(readByBothWorkers);

        int attempted = worker("worker-a").runOnce(10);

        assertEquals(0, attempted, "the losing claimant must not run the external call");
        assertEquals(0, billing.calls, "Billing must not be called twice for one unit");
    }

    /**
     * Fails if a stale-version write is mistaken for an ambiguous external
     * outcome.
     *
     * <p>This is the lease-expiry race: worker A claims, stalls past its lease,
     * worker B claims and completes the unit, then A's call returns and its
     * write is refused. Treating that refusal as "unknown" would reschedule the
     * unit and undo B's terminal state — and for a physical unit, ship again.
     * The worker must stop and leave the winner's row alone.
     */
    @Test
    void aStaleWriteIsNotRescheduled() {
        long taskId = tasks.add(aiCreditTask(5000L));
        tasks.loseRaceOnComplete = true;

        worker("worker-a").runOnce(10);

        assertEquals("DELIVERED", tasks.state(taskId),
                "the winner's terminal state must stand");
        assertEquals(0, tasks.reschedules,
                "a stale write is not an unknown outcome: it must not reschedule the unit");
    }

    // ---- fixtures ----

    private FulfillmentTask aiCreditTask(long amountCents) {
        return new FulfillmentTask(0, ORDER * 10 + 2, ORDER, LINE, "AI_CREDIT", 1L,
                amountCents, 0L, TENANT, "READY", 0, 0);
    }

    private FulfillmentTask physicalTask(long quantity) {
        return new FulfillmentTask(0, ORDER * 10 + 1, ORDER, LINE, "PHYSICAL", quantity,
                0L, 0L, TENANT, "READY", 0, 0);
    }

    // ---- fakes ----

    /** A clock the test moves by hand. */
    static final class MutableClock extends Clock {
        private Instant now;

        MutableClock(Instant now) {
            this.now = now;
        }

        void advance(Duration duration) {
            now = now.plus(duration);
        }

        @Override
        public Instant instant() {
            return now;
        }

        @Override
        public java.time.ZoneId getZone() {
            return ZoneOffset.UTC;
        }

        @Override
        public Clock withZone(java.time.ZoneId zone) {
            return this;
        }
    }

    /** The repository with the real lease semantics, in memory. */
    static final class LeasedTasks implements FulfillmentTaskRepository {
        private final Map<Long, Row> rows = new HashMap<>();
        private final Map<Long, FulfillmentCapture> captures = new HashMap<>();
        private final Map<Long, Long> delivered = new HashMap<>();
        private final Map<Long, String> shipments = new HashMap<>();
        private long next = 1;

        /**
         * When set, {@code due} returns this instead of querying.
         *
         * <p>It models a row the worker read before another instance claimed
         * it: the read cannot see a claim that had not happened yet.
         */
        List<FulfillmentTask> dueAsReadBeforeTheClaim;

        /**
         * When set, the next completion is refused as if another worker had
         * advanced the row first, and that winner's DELIVERED state is what
         * remains. It models a lease that expired mid-call.
         */
        boolean loseRaceOnComplete;

        /** How many times the worker put a unit back for retry. */
        int reschedules;

        private static final class Row {
            FulfillmentTask task;
            Instant nextRunAt = Instant.EPOCH;
            String leaseOwner;
            Instant leaseUntil;
            String lastError;
        }

        long add(FulfillmentTask task) {
            long id = next++;
            Row row = new Row();
            // Each unit is a distinct order line; the canonical reference is
            // derived from it, so two units with one line would be one unit.
            row.task = new FulfillmentTask(id, task.groupId(), task.orderId(), id,
                    task.kind(), task.quantity(), task.amountCents(), task.planId(), task.tenantId(),
                    task.state(), task.attempts(), task.version());
            rows.put(id, row);
            return id;
        }

        String state(long taskId) {
            return rows.get(taskId).task.state();
        }

        /** The canonical reference the executor will send for this unit. */
        String ref(long taskId) {
            FulfillmentTask task = rows.get(taskId).task;
            return new FulfillmentRef(task.kind(), task.orderId(), task.lineId()).encode();
        }

        String leaseOwner(long taskId) {
            return rows.get(taskId).leaseOwner;
        }

        @Override
        public Optional<FulfillmentTask> find(long taskId) {
            return Optional.ofNullable(rows.get(taskId)).map(row -> row.task);
        }

        @Override
        public Optional<String> capturedKind(long taskId) {
            return Optional.ofNullable(captures.get(taskId)).map(FulfillmentCapture::kind);
        }

        @Override
        public Optional<FulfillmentCapture> capture(long taskId) {
            return Optional.ofNullable(captures.get(taskId));
        }

        @Override
        public void capture(long taskId, String kind) {
            FulfillmentTask task = rows.get(taskId).task;
            captures.putIfAbsent(taskId, new FulfillmentCapture(kind,
                    new FulfillmentRef(kind, task.orderId(), task.lineId()).encode(),
                    task.amountCents(), task.planId(), task.tenantId()));
        }

        @Override
        public void save(FulfillmentTask task) {
            Row row = rows.get(task.taskId());
            if (row.task.version() != task.version()) {
                throw new IllegalStateException("task " + task.taskId() + " moved under us");
            }
            row.task = new FulfillmentTask(task.taskId(), task.groupId(), task.orderId(),
                    task.lineId(), task.kind(), task.quantity(), task.amountCents(), task.planId(),
                    task.tenantId(), task.state(), task.attempts(), task.version() + 1);
        }

        @Override
        public void recordDelivered(long taskId, long amountCents) {
            delivered.put(taskId, amountCents);
        }

        @Override
        public void completeDelivered(long taskId, long expectedVersion, long deliveredCents) {
            Row row = rows.get(taskId);
            if (loseRaceOnComplete) {
                // Another worker already completed the unit; this write is stale.
                // The loser still holds its lease, which is what makes a
                // mis-handled refusal destructive.
                loseRaceOnComplete = false;
                row.task = row.task.withState("DELIVERED", row.task.attempts() + 1);
                delivered.put(taskId, deliveredCents);
                throw new TaskMovedException("task " + taskId + " moved under us");
            }
            if (row.task.version() != expectedVersion) {
                throw new TaskMovedException("task " + taskId + " moved under us");
            }
            row.task = row.task.withState("DELIVERED", row.task.attempts() + 1);
            delivered.put(taskId, deliveredCents);
        }

        @Override
        public void recordReversed(long taskId, long refundedCents) {
        }

        @Override
        public void completeShipped(long taskId, long expectedVersion, String trackingRef) {
            Row row = rows.get(taskId);
            if (row.task.version() != expectedVersion) {
                throw new TaskMovedException("task " + taskId + " moved under us");
            }
            shipments.put(taskId, trackingRef);
            row.task = row.task.withState("SHIPPED", row.task.attempts() + 1);
        }

        @Override
        public void recordShipment(long taskId, String trackingRef) {
            shipments.put(taskId, trackingRef);
        }

        @Override
        public int openUnitsInGroup(long groupId, long exceptTaskId) {
            return 0;
        }

        @Override
        public void closeGroup(long groupId) {
        }

        @Override
        public boolean claim(long taskId, String worker, Instant now, Instant leaseUntil) {
            Row row = rows.get(taskId);
            boolean open = row.task.state().equals("READY") || row.task.state().equals("RESULT_UNKNOWN");
            boolean free = row.leaseUntil == null || !row.leaseUntil.isAfter(now);
            if (!open || !free) {
                return false;
            }
            row.task = row.task.withState("EXECUTING", row.task.attempts());
            row.leaseOwner = worker;
            row.leaseUntil = leaseUntil;
            return true;
        }

        @Override
        public void reschedule(long taskId, String worker, String reason, Instant now,
                Instant nextRunAt) {
            Row row = rows.get(taskId);
            if (!worker.equals(row.leaseOwner)) {
                return;
            }
            reschedules++;
            row.task = row.task.withState("RESULT_UNKNOWN", row.task.attempts() + 1);
            row.nextRunAt = nextRunAt;
            row.leaseOwner = null;
            row.leaseUntil = null;
            row.lastError = reason;
        }

        @Override
        public void fail(long taskId, String worker, String reason, Instant now) {
            Row row = rows.get(taskId);
            if (!worker.equals(row.leaseOwner)) {
                return;
            }
            row.task = row.task.withState("FAILED", row.task.attempts() + 1);
            row.leaseOwner = null;
            row.leaseUntil = null;
            row.lastError = reason;
        }

        @Override
        public void release(long taskId, String worker, String reason, Instant now,
                Instant nextRunAt) {
            Row row = rows.get(taskId);
            if (!worker.equals(row.leaseOwner)) {
                return;
            }
            row.task = row.task.withState("READY", row.task.attempts());
            row.nextRunAt = nextRunAt;
            row.leaseOwner = null;
            row.leaseUntil = null;
            row.lastError = reason;
        }

        @Override
        public void schedule(long groupId, long orderId, long lineId, String kind, long quantity,
                long amountCents, long planId, long tenantId) {
        }

        @Override
        public List<FulfillmentTask> due(Instant now, int limit) {
            if (dueAsReadBeforeTheClaim != null) {
                return dueAsReadBeforeTheClaim;
            }
            List<Row> candidates = new ArrayList<>();
            for (Row row : rows.values()) {
                boolean open = row.task.state().equals("READY")
                        || row.task.state().equals("RESULT_UNKNOWN");
                boolean free = row.leaseUntil == null || !row.leaseUntil.isAfter(now);
                if (open && free && !row.nextRunAt.isAfter(now)) {
                    candidates.add(row);
                }
            }
            return candidates.stream()
                    .sorted(Comparator.comparing(row -> row.task.taskId()))
                    .limit(limit)
                    .map(row -> row.task)
                    .toList();
        }
    }

    static final class FakeBilling implements BillingPort {
        private final Map<String, Integer> credits = new HashMap<>();
        boolean commitThenLoseTheResponse;
        boolean alwaysUnknown;
        String refuseForRef;
        int calls;
        long balance;

        @Override
        public CreditOutcome credit(long tenantId, long amountCents, FulfillmentRef ref) {
            calls++;
            if (ref.encode().equals(refuseForRef)) {
                throw new BillingRefusalException("refused " + ref.encode(), null);
            }
            boolean first = credits.getOrDefault(ref.encode(), 0) == 0;
            if (first) {
                credits.put(ref.encode(), 1);
                balance += amountCents;
            }
            if (alwaysUnknown) {
                throw new ExternalOutcomeUnknownException("billing is down");
            }
            if (commitThenLoseTheResponse) {
                commitThenLoseTheResponse = false;
                throw new ExternalOutcomeUnknownException("billing credit timed out after commit");
            }
            return new CreditOutcome(balance, first);
        }

        @Override
        public SubscriptionOutcome activateSubscription(long tenantId, long planId, FulfillmentRef ref) {
            calls++;
            return new SubscriptionOutcome(true, false);
        }

        @Override
        public RefundOutcome refund(long tenantId, long amountCents, String refundRef) {
            return new RefundOutcome(0L);
        }

        @Override
        public CancellationOutcome cancelSubscription(long tenantId, String cancelRef) {
            return new CancellationOutcome(true);
        }

        int countCredits(String ref) {
            return credits.getOrDefault(ref, 0);
        }
    }

    static final class FakeShipments implements PhysicalShipPort {
        int calls;

        @Override
        public String ship(long orderId, long lineId, long quantity, FulfillmentRef ref) {
            calls++;
            return "tracking-" + ref.encode();
        }
    }
}
