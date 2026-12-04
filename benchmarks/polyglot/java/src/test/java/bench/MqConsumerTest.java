package bench;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import bench.v1.Envelope;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicInteger;
import org.junit.jupiter.api.Test;

/**
 * The consumer must apply exactly one effect per event id, and an ACK failure
 * must lead to a redelivery that still applies one effect. The broker is a fake
 * so the test controls delivery and ACK outcomes; the invariant under test is
 * the consumer's, not the broker's.
 *
 * <p>These mirror the Go adapter's tests case for case, including the transient
 * effect failure: a claim-then-apply design loses that event, so both runtimes
 * use apply-then-ack with the effect writing its own record.
 */
class MqConsumerTest {

    /**
     * Hands out messages in order and records ACK calls. It models the broker's
     * visibility timeout: a message received and not ACKed returns to the queue,
     * which is what makes a failed effect recoverable.
     */
    static final class FakeBroker implements MqConsumer.Broker {
        final List<Envelope> pending = new ArrayList<>();
        final List<Envelope> inFlight = new ArrayList<>();
        final List<String> acked = new ArrayList<>();
        int ackFail;

        @Override
        public synchronized List<Envelope> receive(int max) {
            pending.addAll(inFlight);
            inFlight.clear();
            if (pending.isEmpty()) {
                return List.of();
            }
            int n = Math.min(max, pending.size());
            List<Envelope> out = new ArrayList<>(pending.subList(0, n));
            pending.subList(0, n).clear();
            inFlight.addAll(out);
            return out;
        }

        @Override
        public synchronized void ack(Envelope env) throws Exception {
            if (ackFail > 0) {
                ackFail--;
                // An ACK failure means the message stays visible and is redelivered.
                throw new Exception("ack failed");
            }
            inFlight.removeIf(e -> e.getEventId().equals(env.getEventId()));
            acked.add(env.getEventId());
        }
    }

    /**
     * Both halves of the real store: AlreadyApplied reads what committed, and
     * Apply records it in the same step. One implementation backs both, so they
     * cannot disagree.
     */
    static final class MemStore implements MqConsumer.Store {
        private final java.util.Set<String> applied = new java.util.HashSet<>();
        private final java.util.Map<String, Integer> counts = new java.util.HashMap<>();
        int failNext;

        @Override
        public synchronized boolean alreadyApplied(String eventId) {
            return applied.contains(eventId);
        }

        @Override
        public synchronized void apply(Envelope env) throws Exception {
            if (failNext > 0) {
                failNext--;
                throw new Exception("apply failed");
            }
            applied.add(env.getEventId());
            counts.merge(env.getEventId(), 1, Integer::sum);
        }

        synchronized int appliedCount(String id) {
            return counts.getOrDefault(id, 0);
        }
    }

    static Envelope envelope(String id) {
        return Envelope.newBuilder()
                .setEventId(id)
                .setEventType("bench.effect")
                .setSchemaVersion(1)
                .setAggregateId("agg")
                .setAggregateVersion(1)
                .build();
    }

    @Test
    void appliesOneEffectPerEvent() throws Exception {
        FakeBroker broker = new FakeBroker();
        broker.pending.add(envelope("e1"));
        broker.pending.add(envelope("e2"));
        MemStore store = new MemStore();
        new MqConsumer(broker, store).runOnce();

        assertEquals(1, store.appliedCount("e1"));
        assertEquals(1, store.appliedCount("e2"));
        assertEquals(List.of("e1", "e2"), broker.acked);
    }

    /** One ACK failure: the message is redelivered and still applies one effect. */
    @Test
    void redeliveryIsStillOneEffect() throws Exception {
        FakeBroker broker = new FakeBroker();
        broker.pending.add(envelope("e1"));
        broker.ackFail = 1;
        MemStore store = new MemStore();
        MqConsumer c = new MqConsumer(broker, store);

        assertThrows(Exception.class, c::runOnce);
        c.runOnce();

        assertEquals(1, store.appliedCount("e1"));
        assertEquals(List.of("e1"), broker.acked);
    }

    /**
     * The case a claim-then-apply design gets wrong: the effect fails, the
     * message is redelivered, and the event must still be applied.
     */
    @Test
    void retriesEffectAfterTransientFailure() throws Exception {
        FakeBroker broker = new FakeBroker();
        broker.pending.add(envelope("e1"));
        MemStore store = new MemStore();
        store.failNext = 1;
        MqConsumer c = new MqConsumer(broker, store);

        assertThrows(Exception.class, c::runOnce);
        assertTrue(broker.acked.isEmpty(), "acked after a failed effect");

        c.runOnce();
        assertEquals(1, store.appliedCount("e1"));
        assertEquals(List.of("e1"), broker.acked);
    }

    /** A failing effect leaves the message unacked, so it can be retried. */
    @Test
    void doesNotAckBeforeEffect() {
        FakeBroker broker = new FakeBroker();
        broker.pending.add(envelope("e1"));
        MqConsumer c = new MqConsumer(broker, new MqConsumer.Store() {
            @Override
            public boolean alreadyApplied(String eventId) {
                return false;
            }

            @Override
            public void apply(Envelope env) throws Exception {
                throw new Exception("effect failed");
            }
        });

        assertThrows(Exception.class, c::runOnce);
        assertTrue(broker.acked.isEmpty(), "acked before the effect committed");
    }

    /**
     * The Go consumer checks its context before every message and stops the
     * batch on cancellation. The Java side must do the same, or a cancelled
     * consumer would keep applying effects the Go one would have left alone —
     * the two runtimes would not be comparable under shutdown.
     */
    @Test
    void stopsBatchWhenInterrupted() throws Exception {
        FakeBroker broker = new FakeBroker();
        broker.pending.add(envelope("e1"));
        broker.pending.add(envelope("e2"));
        broker.pending.add(envelope("e3"));
        MemStore store = new MemStore();
        MqConsumer c = new MqConsumer(broker, store);
        // Deliver the batch, then cancel before the consumer looks at it.
        Thread.currentThread().interrupt();
        try {
            assertThrows(InterruptedException.class, c::runOnce);
            assertEquals(0, store.appliedCount("e1"), "applied a message after cancellation");
            assertTrue(broker.acked.isEmpty(), "acked after cancellation");
        } finally {
            Thread.interrupted();  // clear the flag for the next test
        }
    }

    /**
     * Eight consumers race on the same message. The store's idempotency, not the
     * consumer's lock, is what keeps the effect at one — the real adapter relies
     * on a unique key, and this is the shape of the race it must absorb.
     */
    @Test
    void survivesConcurrentRedelivery() throws Exception {
        FakeBroker broker = new FakeBroker();
        broker.pending.add(envelope("e1"));
        MemStore store = new MemStore();
        AtomicInteger errors = new AtomicInteger();
        try (ExecutorService pool = Executors.newFixedThreadPool(8)) {
            for (int i = 0; i < 8; i++) {
                pool.submit(() -> {
                    try {
                        new MqConsumer(broker, store).runOnce();
                    } catch (Exception e) {
                        errors.incrementAndGet();
                    }
                });
            }
        }
        assertEquals(1, store.appliedCount("e1"));
        assertEquals(0, errors.get());
    }
}
