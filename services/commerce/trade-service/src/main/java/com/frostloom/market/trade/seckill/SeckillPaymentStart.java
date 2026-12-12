package com.frostloom.market.trade.seckill;

/** The stable provider trade number for one reservation. */
public record SeckillPaymentStart(String tradeNo, boolean reused, long amountCents) {
}
