package bench;

import bench.v1.Envelope;
import java.util.List;

/**
 * The mq_consume scenario: read whether an event already committed, apply the
 * effect, then ACK. The order matters — an event is ACKed only after its effect
 * committed, and a redelivery of an event that already committed is a no-op.
 *
 * <p>Mirrors the Go adapter's {@code mq.Consumer} exactly. The dedup is
 * deliberately not a separate claim step: a claim written before the effect and
 * surviving a failed effect makes the redelivery skip the effect, silently
 * losing the event. The store reports what committed, and the effect writes its
 * own record in the same transaction as the business change, so "applied" and
 * "recorded" cannot disagree.
 */
public final class MqConsumer {

    /** The minimal broker surface. The real adapter wraps the RocketMQ proxy. */
    public interface Broker {
        List<Envelope> receive(int max) throws Exception;

        void ack(Envelope env) throws Exception;
    }

    /**
     * Answers whether an event's effect already committed, and applies the
     * effect. One implementation backs both — the real one with a unique key on
     * event_id written in the effect's own transaction.
     */
    public interface Store {
        boolean alreadyApplied(String eventId) throws Exception;

        void apply(Envelope env) throws Exception;
    }

    private static final int BATCH_SIZE = 16;

    private final Broker broker;
    private final Store store;

    public MqConsumer(Broker broker, Store store) {
        this.broker = broker;
        this.store = store;
    }

    /**
     * Processes one bounded batch. Throws the first error encountered and leaves
     * every message whose effect did not commit unACKed, so the broker
     * redelivers it.
     *
     * <p>{@code synchronized} mirrors the Go consumer's per-consumer mutex: one
     * batch at a time keeps the check/effect/ACK ordering visible. Under virtual
     * threads this pins the carrier for the duration of a batch, which is the
     * behaviour the benchmark is measuring, not an accident.
     */
    public synchronized void runOnce() throws Exception {
        List<Envelope> batch = broker.receive(BATCH_SIZE);
        if (batch == null || batch.isEmpty()) {
            return;
        }
        Exception result = null;
        for (Envelope env : batch) {
            // The Go consumer checks its context before every message; this is
            // the same check. Without it a cancelled consumer would keep
            // applying effects the Go one leaves alone.
            if (Thread.currentThread().isInterrupted()) {
                throw new InterruptedException("consumer cancelled");
            }
            try {
                if (!store.alreadyApplied(env.getEventId())) {
                    // No ACK if this throws: the message stays visible, and because
                    // nothing recorded the event, the retry applies it.
                    store.apply(env);
                }
                broker.ack(env);
            } catch (Exception e) {
                if (result == null) {
                    result = e;
                } else {
                    result.addSuppressed(e);
                }
            }
        }
        if (result != null) {
            throw result;
        }
    }
}
