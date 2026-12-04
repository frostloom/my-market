package bench;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import bench.v1.Envelope;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import org.junit.jupiter.api.Test;

/**
 * The consumer must apply exactly one effect per event id, and an ACK failure
 * must lead to a redelivery that still applies one effect. The broker is a fake
 * so the test controls delivery and ACK outcomes; the invariant under test is
 * the consumer's, not the broker's.
 *
 * <p>Unlike the Redis and MySQL tests these need no external service, so they
 * run unconditionally. They are also parameterised over the thread model: a
 * virtual-thread consumer that blocks on a lock behaves differently from a
 * platform-thread one, and the benchmark's mq_consume scenario runs both.
 */
class MqConsumerTest {

    /** Hands out messages in order and records ACK calls. */
    static final class FakeBroker implements MqConsumer.Broker {
        final List<Envelope> pending = new ArrayList<>();
        final List<String> acked = new ArrayList<>();
        int ackFail;

        @Override
        public synchronized List<Envelope> receive(int max) {
            if (pending.isEmpty()) {
                return List.of();
            }
            int n = Math.min(max, pending.size());
            List<Envelope> out = new ArrayList<>(pending.subList(0, n));
            pending.subList(0, n).clear();
            return out;
        }

        @Override
        public synchronized void ack(Envelope env) throws Exception {
            if (ackFail > 0) {
                ackFail--;
                // An ACK failure means the message stays visible and is redelivered.
                pending.add(env);
                throw new Exception("ack failed");
            }
            acked.add(env.getEventId());
        }
    }

    /** MarkIfNew returns true exactly once per event id. */
    static final class MemDedup implements MqConsumer.Dedup {
        private final java.util.Set<String> seen = new java.util.HashSet<>();

        @Override
        public synchronized boolean markIfNew(String eventId) {
            return seen.add(eventId);
        }
    }

    /** Records one application per event id and detects a duplicate effect. */
    static final class CountingEffect implements MqConsumer.Effect {
        private final java.util.Map<String, Integer> counts = new java.util.HashMap<>();

        @Override
        public synchronized void apply(Envelope env) {
            counts.merge(env.getEventId(), 1, Integer::sum);
        }

        synchronized int applied(String id) {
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
        CountingEffect effect = new CountingEffect();
        MqConsumer c = new MqConsumer(broker, new MemDedup(), effect);

        c.runOnce();

        assertEquals(1, effect.applied("e1"));
        assertEquals(1, effect.applied("e2"));
        assertEquals(List.of("e1", "e2"), broker.acked);
    }

    /**
     * One ACK failure: the message is redelivered, and the second pass must not
     * apply a second effect.
     */
    @Test
    void redeliveryIsStillOneEffect() throws Exception {
        FakeBroker broker = new FakeBroker();
        broker.pending.add(envelope("e1"));
        broker.ackFail = 1;
        CountingEffect effect = new CountingEffect();
        MqConsumer c = new MqConsumer(broker, new MemDedup(), effect);

        // First pass: effect applied, ACK fails, message returns to the queue.
        assertNotNull(assertThrows(Exception.class, c::runOnce), "RunOnce hid the ACK failure");
        // Second pass: redelivery. The idempotent effect must not double-apply.
        c.runOnce();

        assertEquals(1, effect.applied("e1"));
        assertEquals(List.of("e1"), broker.acked);
    }

    /** A failing effect leaves the message unacked, so it can be retried. */
    @Test
    void doesNotAckBeforeEffect() {
        FakeBroker broker = new FakeBroker();
        broker.pending.add(envelope("e1"));
        MqConsumer c = new MqConsumer(broker, new MemDedup(), env -> {
            throw new Exception("effect failed");
        });

        assertThrows(Exception.class, c::runOnce);
        assertTrue(broker.acked.isEmpty(), "acked before the effect committed");
    }

    /** The same batch, driven from a virtual thread, keeps the invariant. */
    @Test
    void virtualThreadConsumerKeepsInvariant() throws Exception {
        try (ExecutorService pool = Executors.newVirtualThreadPerTaskExecutor()) {
            pool.submit(() -> {
                FakeBroker broker = new FakeBroker();
                broker.pending.add(envelope("v1"));
                broker.ackFail = 1;
                CountingEffect effect = new CountingEffect();
                MqConsumer c = new MqConsumer(broker, new MemDedup(), effect);
                assertThrows(Exception.class, c::runOnce);
                c.runOnce();
                assertEquals(1, effect.applied("v1"));
                return null;
            }).get();
        }
    }
}
