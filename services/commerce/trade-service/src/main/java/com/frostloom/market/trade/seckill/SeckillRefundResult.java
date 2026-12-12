package com.frostloom.market.trade.seckill;

/** The durable refund state returned to the order authority client. */
public record SeckillRefundResult(String status, long refundCents) {
}
