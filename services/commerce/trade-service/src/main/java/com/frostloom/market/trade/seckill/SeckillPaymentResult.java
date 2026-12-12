package com.frostloom.market.trade.seckill;

/** The order state after a callback; compensation is separate from that state. */
public record SeckillPaymentResult(String orderStatus, String compensationStatus) {
}
