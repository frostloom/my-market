package com.frostloom.market.trade.messaging.rocketmq;

import com.frostloom.market.trade.seckill.SeckillConflictException;
import com.frostloom.market.trade.seckill.SeckillOrderConsumer;
import com.frostloom.market.trade.seckill.SeckillReservationCommand;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;

/**
 * Turns one delivered seckill message into a decision.
 *
 * <p>Three outcomes, and they are deliberately different:
 *
 * <ul>
 *   <li><b>Applied</b> — the order exists (or already existed). Acknowledge.
 *   <li><b>Poison</b> — the message is wrong in a way no retry can fix: a
 *       malformed envelope, an invalid release reason, or a reservation whose
 *       frozen facts conflict with Trade's allocation.
 *       Record it durably, then acknowledge, so it cannot block the topic
 *       forever.
 *   <li><b>Retry</b> — the database or another dependency failed. Do not
 *       acknowledge; the broker redelivers the same message and the same
 *       reservation id makes the second attempt a no-op.
 * </ul>
 *
 * <p>The distinction that matters most is the last one: an infrastructure
 * failure is never poison. Treating it as poison would drop a buyer's order;
 * treating poison as retry would stall the topic. The two are separated by
 * whether the failure is the message's fault or the world's.
 */
public final class RocketMqSeckillWorker {

    /** Go's release command. */
    static final String RELEASE_REQUESTED = "seckill.reservation.release_requested";
    static final String CAMPAIGN_END_REQUESTED = "seckill.campaign.end_requested";
    static final String PROMOTION_PREPARE = "promotion.prepare";

    private final RocketMqEnvelopeCodec codec;
    private final SeckillOrderConsumer orders;
    private final InboxFailureStore failures;
    private final String topic;

    public RocketMqSeckillWorker(RocketMqEnvelopeCodec codec, SeckillOrderConsumer orders,
            InboxFailureStore failures, String topic) {
        this.codec = codec;
        this.orders = orders;
        this.failures = failures;
        this.topic = topic;
    }

    /** What happened to one message, and therefore whether to acknowledge it. */
    public enum Outcome {
        APPLIED,
        POISON,
        RETRY;

        public boolean acknowledge() {
            return this != RETRY;
        }
    }

    /**
     * Handles one message.
     *
     * @param messageId the broker's id, the identity a poison record is keyed on
     * @param body the raw bytes, digested before any parsing
     */
    public Outcome handle(String messageId, byte[] body) {
        String eventId = null;
        try {
            String eventType = peekEventType(body);
            if (PROMOTION_PREPARE.equals(eventType)) {
                var prepare = codec.decodePromotionPrepare(body);
                eventId = Long.toString(prepare.activityId());
                orders.provision(prepare);
                return Outcome.APPLIED;
            }
            if (RELEASE_REQUESTED.equals(eventType)) {
                var release = codec.decodeRelease(body);
                eventId = release.reservationId();
                orders.release(release.reservationId(), release.reason());
                return Outcome.APPLIED;
            }
            if (CAMPAIGN_END_REQUESTED.equals(eventType)) {
                var end = codec.decodeCampaignEnd(body);
                eventId = Long.toString(end.activityId());
                orders.closeCampaignByExternalAllocation(end.allocationId(), end.activityId());
                return Outcome.APPLIED;
            }
            SeckillReservationCommand command = codec.decodeReservation(body);
            eventId = command.reservationId();
            orders.createOrder(command);
            return Outcome.APPLIED;
        } catch (SeckillConflictException conflict) {
            // Trade's own authority says this command can never work: the
            // allocation is not this activity's, the window closed, or the
            // stock is gone. Redelivery cannot change any of that.
            record(messageId, eventId, body, describe(conflict));
            return Outcome.POISON;
        } catch (IllegalArgumentException | NullPointerException malformed) {
            // The message itself is wrong: identity, shape or frozen facts.
            record(messageId, eventId, body, describe(malformed));
            return Outcome.POISON;
        } catch (RuntimeException dependency) {
            // The world is wrong: a database outage, a lock timeout, a missing
            // allocation row that a Trade operation has not committed yet.
            // Redelivery is the recovery, so do not acknowledge.
            return Outcome.RETRY;
        }
    }

    /**
     * Reads the event type without trusting the rest of the envelope.
     *
     * <p>Only a release needs this early look; a reservation is fully validated
     * by the codec. If the body has no readable type the codec's own error is
     * the better diagnosis, so this returns null and lets it speak.
     */
    private String peekEventType(byte[] body) {
        try {
            return codec.decode(body).eventType();
        } catch (IllegalArgumentException notAnEnvelope) {
            return null;
        }
    }

    private void record(String messageId, String eventId, byte[] body, String reason) {
        failures.record(topic, messageId, eventId, sha256(body), body.length, reason);
    }

    private static String describe(RuntimeException failure) {
        String message = failure.getMessage();
        return message == null || message.isBlank()
                ? failure.getClass().getSimpleName()
                : message;
    }

    static String sha256(byte[] body) {
        try {
            StringBuilder hex = new StringBuilder();
            for (byte b : MessageDigest.getInstance("SHA-256").digest(body)) {
                hex.append(String.format("%02x", b));
            }
            return hex.toString();
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException("SHA-256 is required by the JDK", e);
        }
    }

    /** The topic this worker is bound to, for logs and poison records. */
    public String topic() {
        return topic;
    }

    /**
     * Drains the source, acknowledging exactly the outcomes that are safe.
     *
     * <p>This is the only place that decides whether a message is retired. An
     * APPLIED or POISON outcome is acknowledged; a RETRY outcome is left alone
     * so the broker redelivers it. A failure to acknowledge is itself not fatal:
     * the message comes back and the worker's idempotency makes that harmless.
     *
     * @return how many messages were received and handled
     */
    public int drain(SeckillMessageSource source, int max) throws Exception {
        int handled = 0;
        for (int i = 0; i < max; i++) {
            SeckillMessageSource.Delivery delivery = source.receive();
            if (delivery == null) {
                break;
            }
            handled++;
            Outcome outcome = handle(delivery.messageId(), delivery.body());
            if (outcome.acknowledge()) {
                source.acknowledge(delivery);
            } else {
                // Hand it back and end the batch. A dependency that failed for
                // this message will fail for the next; carrying on would burn
                // the batch on a dead database, and a real SimpleConsumer would
                // hand the same in-flight message back unchanged.
                source.release(delivery);
                break;
            }
        }
        return handled;
    }
}
