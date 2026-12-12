package com.frostloom.market.trade.seckill;

import java.time.Instant;

/** One reservation as the Go authority RPC sees it. */
public record SeckillOrderState(
        String reservationId,
        String status,
        String closedReason,
        Instant createdAt,
        int kind) {
}
