package com.frostloom.market.trade.checkout;

import java.util.List;

/** One merchant's share of a preview. */
public record PreviewMerchantOrder(long shopId, long payableCents, List<Long> lineIds) {

    public PreviewMerchantOrder {
        lineIds = List.copyOf(lineIds);
    }
}
