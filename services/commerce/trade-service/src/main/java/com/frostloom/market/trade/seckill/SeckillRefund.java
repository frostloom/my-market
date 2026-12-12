package com.frostloom.market.trade.seckill;

/** One refund intent for a paid seckill order. */
public record SeckillRefund(
        long refundId,
        long orderId,
        String refundRef,
        long amountCents,
        String status) {
}
