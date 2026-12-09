package com.frostloom.market.trade.seckill;

import java.time.Instant;
import java.util.List;

/**
 * The operator's read of the seckill campaign and its poison log.
 *
 * <p>Separate from {@link SeckillOrderRepository} because it serves a different
 * audience: the consumer's port is about turning a command into an order, this
 * one is about seeing what a campaign sold and which messages it refused.
 */
public interface SeckillOperationsRepository {

    /**
     * Allocations, optionally narrowed to one activity.
     *
     * <p>{@code activityId} of {@code null} is every allocation, which is what
     * an operator looking for a stuck campaign starts with.
     */
    List<Campaign> campaigns(Long activityId, int limit);

    /** One allocation's reservations, newest first. */
    List<Reservation> reservations(long allocationId, int limit);

    /** Messages the consumer refused, newest first. */
    List<PoisonMessage> poison(int limit);

    /**
     * One allocation as the operator sees it.
     *
     * <p>The three counters reconcile at every moment:
     * {@code quantity = held + returned + sellable}. They are returned
     * separately rather than pre-summed so a screen can show the reconciliation
     * instead of asking the operator to trust one number.
     */
    record Campaign(long allocationId, long skuId, Long activityId, String campaignRef,
            long quantity, long held, long returned, long sellable, long reservationCount,
            long releasedCount) {
    }

    /** One reservation that became an order. */
    record Reservation(long orderId, String reservationId, long allocationId, long activityId,
            long skuId, long quantity, long seckillPriceCents, long ordinaryPriceCents,
            boolean released, Instant acceptedAt, Instant releasedAt) {
    }

    /**
     * One message the consumer could not apply.
     *
     * <p>Only identity, a digest and a reason are kept: the raw body may carry a
     * buyer's data, and a failure log is not a second copy of it.
     */
    record PoisonMessage(long id, String topic, String messageId, String eventId,
            String payloadSha, int payloadLen, String reason, Instant createdAt) {
    }
}
