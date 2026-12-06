package com.frostloom.market.trade.order;

import java.util.List;

/** One shop's share of a checkout. */
public record MerchantOrder(long merchantOrderId, long shopId, long payableCents, List<Long> lineIds) {

    public MerchantOrder {
        lineIds = List.copyOf(lineIds);
    }
}
