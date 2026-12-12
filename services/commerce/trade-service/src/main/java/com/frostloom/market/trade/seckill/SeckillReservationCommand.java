package com.frostloom.market.trade.seckill;

/**
 * The RocketMQ command Go's seckill publishes when a buyer's reservation is
 * accepted.
 *
 * <p>{@code reservationId} is the stable business id and Trade's idempotency
 * key: the transport is at-least-once, so the same command arrives more than
 * once and must produce one order. The snapshot is what Go froze at acceptance
 * and Trade never re-reads Go's live rows.
 */
public record SeckillReservationCommand(
        String reservationId,
        long tenantId,
        long allocationId,
        SeckillReservationSnapshot snapshot) {

    public SeckillReservationCommand {
        if (reservationId == null || reservationId.isBlank()) {
            throw new IllegalArgumentException("reservationId must not be blank");
        }
        if (allocationId <= 0) {
            throw new IllegalArgumentException("allocationId must be positive");
        }
    }

    /** Keeps older in-process callers source-compatible while tenant 0 is upgraded. */
    public SeckillReservationCommand(String reservationId, long allocationId,
            SeckillReservationSnapshot snapshot) {
        this(reservationId, 0, allocationId, snapshot);
    }
}
