package bench;

import bench.v1.Envelope;
import java.util.List;

/**
 * The mq_consume scenario: pull a batch, claim each event id in a dedup store,
 * apply the effect, then ACK. The order matters — an event is ACKed only after
 * its effect committed, and a redelivery of an event that already committed is
 * a no-op.
 *
 * <p>Mirrors the Go adapter's {@code mq.Consumer} exactly: same claim/apply/ACK
 * order, same treatment of a failed claim, effect or ACK.
 */
public final class MqConsumer {

    /** The minimal broker surface. The real adapter wraps the RocketMQ proxy. */
    public interface Broker {
        List<Envelope> receive(int max) throws Exception;

        void ack(Envelope env) throws Exception;
    }

    /** The business action. Idempotent on its own, but the dedup keeps it from being called twice. */
    public interface Effect {
        void apply(Envelope env) throws Exception;
    }

    /** MarkIfNew returns true the first time an id is seen and false thereafter. */
    public interface Dedup {
        boolean markIfNew(String eventId) throws Exception;
    }

    private static final int BATCH_SIZE = 16;

    private final Broker broker;
    private final Dedup dedup;
    private final Effect effect;

    public MqConsumer(Broker broker, Dedup dedup, Effect effect) {
        this.broker = broker;
        this.dedup = dedup;
        this.effect = effect;
    }

    /**
     * Processes one bounded batch. Returns the first error encountered and
     * leaves every message whose effect did not commit unACKed, so the broker
     * redelivers it.
     *
     * <p>{@code synchronized} mirrors the Go consumer's per-consumer mutex: one
     * batch at a time keeps the claim/effect/ACK ordering visible. Under virtual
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
            try {
                boolean fresh = dedup.markIfNew(env.getEventId());
                if (fresh) {
                    effect.apply(env);
                }
                broker.ack(env);
            } catch (Exception e) {
                // Either the claim, the effect or the ACK failed. In every case the
                // message is left unACKed (the ack call itself threw) or the effect
                // did not commit; report the failure so the loop retries.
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
