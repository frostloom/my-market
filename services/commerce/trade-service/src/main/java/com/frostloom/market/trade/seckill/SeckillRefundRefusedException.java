package com.frostloom.market.trade.seckill;

/** The provider definitively refused the refund; replay cannot help. */
public final class SeckillRefundRefusedException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public SeckillRefundRefusedException(String message) {
        super(message);
    }
}
