package com.frostloom.market.trade.checkout;

/** A line as it appears in a preview, with its allocated amount. */
public record PreviewLine(
        long lineId,
        long skuId,
        long productId,
        long shopId,
        long quantity,
        long unitPriceCents,
        long allocatedCents,
        String entitlementPlanRef) {
}
