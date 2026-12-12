package com.frostloom.market.trade.seckill;

/** The external provider's idempotent refund operation. */
@FunctionalInterface
public interface SeckillRefundChannel {

    long refund(SeckillRefundTask task);
}
