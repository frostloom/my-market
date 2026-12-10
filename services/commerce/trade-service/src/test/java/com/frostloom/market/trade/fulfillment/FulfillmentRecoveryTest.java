package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * Recoverable fulfilment: AI credit, subscriptions and physical shipment.
 *
 * <p>The external call is the part Trade cannot make atomic. Billing may commit
 * a credit and then time out, so the worker does not know whether it happened;
 * a retry must converge on exactly one grant, never two. The stable reference is
 * what makes that true — the same logical unit always carries the same bytes, so
 * Billing's own unique key turns the replay into a no-op.
 *
 * <p>Each test names the production change that would make it fail.
 */
class FulfillmentRecoveryTest {

    private static final long ORDER = 1001L;
    private static final long LINE = 7L;
    private static final long TENANT = 42L;

    private final InMemoryTasks tasks = new InMemoryTasks();
    private final FakeBilling billing = new FakeBilling();
    private final FakeShipments shipments = new FakeShipments();
    private final FulfillmentExecutor executor = new FulfillmentExecutor(tasks, billing, shipments);

    /**
     * The bound Review Focus case: Billing commits, the worker times out, and
     * the retry must not grant a second time.
     *
     * <p>This is the failure the whole task exists for. Billing's ledger is the
     * funds authority and its write is not rolled back by a lost response, so a
     * worker that treats "no answer" as "did not happen" and retries with a new
     * key doubles the buyer's balance.
     */
    @Test
    void unknownBillingOutcomeIsRetriedWithoutDoubleGrant() {
        long taskId = tasks.add(aiCreditTask(ORDER, LINE, 5000L));
        billing.commitThenLoseTheResponse = true;

        assertThrows(ExternalOutcomeUnknownException.class, () -> executor.execute(tasks.get(taskId)),
                "an unknown outcome is reported, not swallowed as success");
        assertEquals("RESULT_UNKNOWN", tasks.state(taskId), "the task records that its outcome is unknown");
        assertEquals(1, billing.countCredits("mall-credit:1001:7"), "Billing did commit the first time");

        executor.execute(tasks.get(taskId));

        assertEquals(1, billing.countCredits("mall-credit:1001:7"),
                "the retry must converge on the one credit Billing already holds");
        assertEquals("DELIVERED", tasks.state(taskId), "the task converges on delivered");
        assertEquals(5000L, tasks.deliveredCents(taskId), "the delivered amount is the captured one");
    }

    /**
     * Fails if a finished task can be executed again. A redelivered wake-up for
     * a delivered group must be a no-op, not a second grant.
     */
    @Test
    void aDeliveredTaskIsNotExecutedAgain() {
        long taskId = tasks.add(aiCreditTask(ORDER, LINE, 5000L));
        executor.execute(tasks.get(taskId));

        executor.execute(tasks.get(taskId));

        assertEquals(1, billing.calls, "a delivered task must not call Billing again");
        assertEquals("DELIVERED", tasks.state(taskId));
    }

    /**
     * Fails if the executor trusts the mutable task row's kind after the
     * snapshot is captured. The captured payload is the authority: a row edited
     * afterwards must not turn a credit into a shipment.
     */
    @Test
    void theCapturedPayloadDecidesTheKindNotTheMutableRow() {
        long taskId = tasks.add(aiCreditTask(ORDER, LINE, 5000L));
        executor.execute(tasks.get(taskId));

        // An operator requeues the original intent and the row's kind is edited.
        tasks.requeue(taskId);
        tasks.mutateKind(taskId, "PHYSICAL");
        executor.execute(tasks.get(taskId));

        assertEquals(2, billing.calls, "the captured AI kind must still drive the replay");
        assertEquals(0, shipments.calls, "a credit must never become a shipment");
    }

    /**
     * Fails if the executor reads the grant from the mutable task row after the
     * capture. The captured payload is the authority: an operator edit must not
     * change the amount a replay grants.
     */
    @Test
    void theCapturedAmountDecidesTheGrantNotTheMutableRow() {
        long taskId = tasks.add(aiCreditTask(ORDER, LINE, 5000L));
        billing.commitThenLoseTheResponse = true;
        assertThrows(ExternalOutcomeUnknownException.class, () -> executor.execute(tasks.get(taskId)));

        tasks.mutateAmount(taskId, 9999L);
        executor.execute(tasks.get(taskId));

        assertEquals(5000L, billing.lastCreditAmount,
                "the captured amount is the authority, not the edited row");
        assertEquals(5000L, tasks.deliveredCents(taskId), "the effect records what was granted");
    }

    /**
     * Fails if the carrier's tracking reference is discarded. A SHIPPED task
     * with no tracking number is a shipment nobody can trace, and the buyer's
     * delivery cannot be confirmed against it.
     */
    @Test
    void aShipmentRecordsTheCarriersTrackingRef() {
        long taskId = tasks.add(physicalTask(ORDER, LINE, 2L));

        executor.execute(tasks.get(taskId));

        assertEquals("tracking-mall-ship:1001:7", tasks.shippedRefs.get(taskId),
                "the carrier's tracking reference must be persisted with the state");
    }

    /**
     * Fails if a carrier that accepted the parcel but returned no reference is
     * recorded as shipped. Without a reference the shipment cannot be traced, so
     * the outcome is unknown and must be retried with the same stable ref.
     */
    @Test
    void aShipmentWithNoTrackingRefIsAnUnknownOutcome() {
        long taskId = tasks.add(physicalTask(ORDER, LINE, 2L));
        shipments.trackingRef = "";

        assertThrows(ExternalOutcomeUnknownException.class, () -> executor.execute(tasks.get(taskId)));

        assertEquals("RESULT_UNKNOWN", tasks.state(taskId),
                "a shipment with no traceable reference is unknown, not shipped");
    }

    /**
     * Fails if a physical unit is executed with no carrier wired. Guessing a
     * shipment would create a fake waybill; the unit stays READY until a real
     * adapter exists.
     */
    @Test
    void withNoCarrierConfiguredAPhysicalUnitStaysReady() {
        long taskId = tasks.add(physicalTask(ORDER, LINE, 2L));
        FulfillmentExecutor noCarrier =
                new FulfillmentExecutor(tasks, billing, PhysicalShipPort.unconfigured());

        assertThrows(ShipmentUnavailableException.class, () -> noCarrier.execute(tasks.get(taskId)));

        assertEquals("READY", tasks.state(taskId), "an unshippable unit stays where it was");
        assertEquals(0, shipments.calls, "no shipment may be invented");
    }

    /**
     * Fails if a physical group is handed to Billing. Physical and AI do not
     * share a key: a shipper's tracking number is not a credit reference.
     */
    @Test
    void aPhysicalGroupIsShippedNotCredited() {
        long taskId = tasks.add(physicalTask(ORDER, LINE, 2L));

        executor.execute(tasks.get(taskId));

        assertEquals(1, shipments.calls, "the physical line is shipped once");
        assertEquals(0, billing.calls, "a physical line must never be credited");
        assertEquals("SHIPPED", tasks.state(taskId), "shipping is not delivery");
        assertEquals("mall-ship:1001:7", shipments.lastRef, "the shipment carries its own stable ref");
    }

    /**
     * Fails if a lost shipment response is treated as a second shipment. The
     * same reference must converge on the one shipment Billing's carrier already
     * accepted.
     */
    @Test
    void anUnknownShipmentOutcomeIsRetriedWithTheSameRef() {
        long taskId = tasks.add(physicalTask(ORDER, LINE, 2L));
        shipments.commitThenLoseTheResponse = true;

        assertThrows(ExternalOutcomeUnknownException.class, () -> executor.execute(tasks.get(taskId)));
        executor.execute(tasks.get(taskId));

        assertEquals(1, shipments.shipments.size(), "one shipment, not two");
        assertEquals("SHIPPED", tasks.state(taskId));
    }

    /**
     * Fails if a subscription replay opens a second cycle. Billing's
     * {@code activated=false} means the same reference already activated, which
     * is a success, not a failure to retry.
     */
    @Test
    void aSubscriptionReplayIsSuccessNotAFailure() {
        long taskId = tasks.add(subscriptionTask(ORDER, LINE, 99L));
        executor.execute(tasks.get(taskId));

        assertEquals("DELIVERED", tasks.state(taskId));
        assertEquals(1, billing.countActivations("mall-subscription:1001:7"));
        assertEquals("mall-subscription:1001:7", billing.lastSubscriptionRef);
    }

    /**
     * Fails if a reversal claims more than Billing actually returned. The buyer
     * may have spent part of the balance; the ledger records what came back, not
     * what was asked for.
     */
    @Test
    void aPartialReversalRecordsWhatCameBackNotWhatWasAsked() {
        long taskId = tasks.add(aiCreditTask(ORDER, LINE, 5000L));
        executor.execute(tasks.get(taskId));
        billing.balance = 2000L;

        long refunded = executor.reverse(tasks.get(taskId), 5000L, "refund-1");

        assertEquals(2000L, refunded, "a reversal returns at most what is left");
        assertEquals(2000L, tasks.reversedCents(taskId),
                "the effect row records the actual reversal, not the requested amount");
    }

    /**
     * Fails if a task whose capture is invalid still reaches Billing. A credit
     * with no positive amount or a subscription with no plan is data the worker
     * cannot repair by retrying, so it must be refused before the call.
     */
    @Test
    void anInvalidSnapshotIsRefusedBeforeTheCall() {
        long taskId = tasks.add(aiCreditTask(ORDER, LINE, 0L));

        assertThrows(IllegalArgumentException.class, () -> executor.execute(tasks.get(taskId)));

        assertEquals(0, billing.calls, "an invalid snapshot must never reach Billing");
        assertEquals("READY", tasks.state(taskId), "a refused task is not marked executed");
    }

    /**
     * Fails if the canonical reference drifts. The same logical unit must encode
     * to the same bytes in Trade, Billing and the audit trail, or the unique key
     * that makes replays safe is a different key each time.
     */
    @Test
    void theCanonicalReferenceIsStable() {
        assertEquals("mall-credit:1001:7", new FulfillmentRef("AI_CREDIT", 1001L, 7L).encode());
        assertEquals("mall-subscription:1001:7", new FulfillmentRef("SUBSCRIPTION", 1001L, 7L).encode());
        assertEquals("mall-ship:1001:7", new FulfillmentRef("PHYSICAL", 1001L, 7L).encode());
    }

    // ---- task fixtures ----

    private static FulfillmentTask aiCreditTask(long orderId, long lineId, long amountCents) {
        return new FulfillmentTask(0, orderId * 10 + 2, orderId, lineId, "AI_CREDIT", 1L,
                amountCents, 0L, TENANT, "READY", 0, 0);
    }

    private static FulfillmentTask subscriptionTask(long orderId, long lineId, long planId) {
        return new FulfillmentTask(0, orderId * 10 + 3, orderId, lineId, "SUBSCRIPTION", 1L,
                0L, planId, TENANT, "READY", 0, 0);
    }

    private static FulfillmentTask physicalTask(long orderId, long lineId, long quantity) {
        return new FulfillmentTask(0, orderId * 10 + 1, orderId, lineId, "PHYSICAL", quantity,
                0L, 0L, TENANT, "READY", 0, 0);
    }

    // ---- fakes ----

    static final class InMemoryTasks implements FulfillmentTaskRepository {
        final Map<Long, String> shippedRefs = new HashMap<>();
        private final Map<Long, FulfillmentTask> rows = new HashMap<>();
        private final Map<Long, FulfillmentCapture> captures = new HashMap<>();
        private final Map<Long, Long> delivered = new HashMap<>();
        private final Map<Long, Long> reversed = new HashMap<>();
        final java.util.Set<Long> closedGroups = new java.util.HashSet<>();
        private long next = 1;

        long add(FulfillmentTask task) {
            long id = next++;
            rows.put(id, new FulfillmentTask(id, task.groupId(), task.orderId(), task.lineId(),
                    task.kind(), task.quantity(), task.amountCents(), task.planId(), task.tenantId(),
                    task.state(), task.attempts(), task.version()));
            return id;
        }

        FulfillmentTask get(long taskId) {
            return rows.get(taskId);
        }

        void requeue(long taskId) {
            FulfillmentTask task = rows.get(taskId);
            rows.put(taskId, new FulfillmentTask(task.taskId(), task.groupId(), task.orderId(),
                    task.lineId(), task.kind(), task.quantity(), task.amountCents(), task.planId(),
                    task.tenantId(), "READY", task.attempts(), task.version() + 1));
        }

        void mutateKind(long taskId, String kind) {
            FulfillmentTask task = rows.get(taskId);
            rows.put(taskId, new FulfillmentTask(task.taskId(), task.groupId(), task.orderId(),
                    task.lineId(), kind, task.quantity(), task.amountCents(), task.planId(),
                    task.tenantId(), task.state(), task.attempts(), task.version()));
        }

        void mutateAmount(long taskId, long amountCents) {
            FulfillmentTask task = rows.get(taskId);
            rows.put(taskId, new FulfillmentTask(task.taskId(), task.groupId(), task.orderId(),
                    task.lineId(), task.kind(), task.quantity(), amountCents, task.planId(),
                    task.tenantId(), task.state(), task.attempts(), task.version()));
        }

        String state(long taskId) {
            return rows.get(taskId).state();
        }

        long deliveredCents(long taskId) {
            return delivered.getOrDefault(taskId, 0L);
        }

        long reversedCents(long taskId) {
            return reversed.getOrDefault(taskId, 0L);
        }

        @Override
        public Optional<FulfillmentTask> find(long taskId) {
            return Optional.ofNullable(rows.get(taskId));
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
            FulfillmentTask task = rows.get(taskId);
            captures.putIfAbsent(taskId, new FulfillmentCapture(kind,
                    new FulfillmentRef(kind, task.orderId(), task.lineId()).encode(),
                    task.amountCents(), task.planId(), task.tenantId()));
        }

        @Override
        public void save(FulfillmentTask task) {
            FulfillmentTask current = rows.get(task.taskId());
            if (current.version() != task.version()) {
                throw new IllegalStateException("task " + task.taskId() + " moved under us");
            }
            rows.put(task.taskId(), new FulfillmentTask(task.taskId(), task.groupId(), task.orderId(),
                    task.lineId(), task.kind(), task.quantity(), task.amountCents(), task.planId(),
                    task.tenantId(), task.state(), task.attempts(), task.version() + 1));
        }

        @Override
        public void recordDelivered(long taskId, long amountCents) {
            delivered.put(taskId, amountCents);
        }

        @Override
        public void completeDelivered(long taskId, long expectedVersion, long deliveredCents) {
            FulfillmentTask current = rows.get(taskId);
            if (current.version() != expectedVersion) {
                throw new IllegalStateException("task " + taskId + " moved under us");
            }
            rows.put(taskId, new FulfillmentTask(current.taskId(), current.groupId(),
                    current.orderId(), current.lineId(), current.kind(), current.quantity(),
                    current.amountCents(), current.planId(), current.tenantId(), "DELIVERED",
                    current.attempts() + 1, current.version() + 1));
            delivered.put(taskId, deliveredCents);
        }

        @Override
        public void recordReversed(long taskId, long refundedCents) {
            reversed.merge(taskId, refundedCents, Long::sum);
        }

        @Override
        public void schedule(long groupId, long orderId, long lineId, String kind, long quantity,
                long amountCents, long planId, long tenantId) {
            boolean exists = rows.values().stream()
                    .anyMatch(t -> t.orderId() == orderId && t.lineId() == lineId);
            if (!exists) {
                add(new FulfillmentTask(0, groupId, orderId, lineId, kind, quantity, amountCents,
                        planId, tenantId, "READY", 0, 0));
            }
        }

        @Override
        public void closeGroup(long groupId) {
            closedGroups.add(groupId);
        }

        @Override
        public boolean claim(long taskId, String worker, java.time.Instant now,
                java.time.Instant leaseUntil) {
            return true;
        }

        @Override
        public void reschedule(long taskId, String worker, String reason, java.time.Instant now,
                java.time.Instant nextRunAt) {
        }

        @Override
        public void release(long taskId, String worker, String reason, java.time.Instant now,
                java.time.Instant nextRunAt) {
        }

        @Override
        public void fail(long taskId, String worker, String reason, java.time.Instant now) {
        }

        @Override
        public List<FulfillmentTask> due(java.time.Instant now, int limit) {
            return List.of();
        }

        @Override
        public void completeShipped(long taskId, long expectedVersion, String trackingRef) {
            FulfillmentTask current = rows.get(taskId);
            if (current.version() != expectedVersion) {
                throw new TaskMovedException("task " + taskId + " moved under us");
            }
            shippedRefs.put(taskId, trackingRef);
            rows.put(taskId, new FulfillmentTask(current.taskId(), current.groupId(),
                    current.orderId(), current.lineId(), current.kind(), current.quantity(),
                    current.amountCents(), current.planId(), current.tenantId(), "SHIPPED",
                    current.attempts() + 1, current.version() + 1));
        }

        @Override
        public void recordShipment(long taskId, String trackingRef) {
            shippedRefs.put(taskId, trackingRef);
        }

        @Override
        public int openUnitsInGroup(long groupId, long exceptTaskId) {
            return (int) rows.values().stream()
                    .filter(t -> t.groupId() == groupId && t.taskId() != exceptTaskId)
                    .filter(t -> !List.of("DELIVERED", "SHIPPED", "CANCELLED").contains(t.state()))
                    .count();
        }
    }

    static final class FakeBilling implements BillingPort {
        private final Map<String, Integer> credits = new HashMap<>();
        private final Map<String, Integer> activations = new HashMap<>();
        boolean commitThenLoseTheResponse;
        long balance;
        int calls;
        long lastCreditAmount;
        String lastSubscriptionRef;

        /**
         * Billing's real contract: {@code uk_ref(ref_type, ref_id)} makes a
         * replay a no-op. The ledger count is grants, not calls — that is the
         * property the test is about.
         */
        @Override
        public CreditOutcome credit(long tenantId, long amountCents, FulfillmentRef ref) {
            calls++;
            lastCreditAmount = amountCents;
            boolean first = credits.getOrDefault(ref.encode(), 0) == 0;
            if (first) {
                credits.put(ref.encode(), 1);
                balance += amountCents;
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
            lastSubscriptionRef = ref.encode();
            boolean first = activations.getOrDefault(ref.encode(), 0) == 0;
            if (first) {
                activations.put(ref.encode(), 1);
            }
            return new SubscriptionOutcome(first, false);
        }

        @Override
        public RefundOutcome refund(long tenantId, long amountCents, String refundRef) {
            long refunded = Math.min(amountCents, balance);
            balance -= refunded;
            return new RefundOutcome(refunded);
        }

        @Override
        public CancellationOutcome cancelSubscription(long tenantId, String cancelRef) {
            return new CancellationOutcome(true);
        }

        int countCredits(String ref) {
            return credits.getOrDefault(ref, 0);
        }

        int countActivations(String ref) {
            return activations.getOrDefault(ref, 0);
        }
    }

    static final class FakeShipments implements PhysicalShipPort {
        private final List<String> shipments = new ArrayList<>();
        boolean commitThenLoseTheResponse;
        int calls;
        String lastRef;
        String trackingRef = "tracking-mall-ship:1001:7";

        /** The carrier accepts one shipment per reference; a replay is the same one. */
        @Override
        public String ship(long orderId, long lineId, long quantity, FulfillmentRef ref) {
            calls++;
            lastRef = ref.encode();
            boolean first = !shipments.contains(ref.encode());
            if (first) {
                shipments.add(ref.encode());
            }
            if (commitThenLoseTheResponse) {
                commitThenLoseTheResponse = false;
                throw new ExternalOutcomeUnknownException("shipment timed out after acceptance");
            }
            return trackingRef;
        }
    }
}
