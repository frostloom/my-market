package com.frostloom.market.trade.seckill;

import java.time.Instant;

/** One due refund joined to the order facts its completion needs. */
public record SeckillRefundTask(
        long refundId,
        long orderId,
        String reservationId,
        long allocationId,
        long skuId,
        long quantity,
        long amountCents,
        String refundRef,
        String status,
        int attempts,
        Instant nextRunAt) {
}
