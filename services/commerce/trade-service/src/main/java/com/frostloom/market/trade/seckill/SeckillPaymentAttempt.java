package com.frostloom.market.trade.seckill;

/** One provider payment opened for a seckill reservation. */
public record SeckillPaymentAttempt(
        long attemptId,
        long orderId,
        String tradeNo,
        String provider,
        long amountCents,
        String status,
        boolean signatureVerified) {
}
