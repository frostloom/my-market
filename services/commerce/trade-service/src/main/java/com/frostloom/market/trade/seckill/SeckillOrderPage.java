package com.frostloom.market.trade.seckill;

import java.util.List;

/** One keyset page of a tenant's seckill orders. */
public record SeckillOrderPage(
        List<SeckillPaymentOrder> items,
        String nextCursor,
        boolean hasMore) {

    public SeckillOrderPage {
        items = List.copyOf(items);
    }
}
