package com.frostloom.market.trade.order;

/** Per-shop counters for the merchant dashboard. */
public interface ShopOverviewReader {

    Overview forShop(long shopId);

    record Overview(long shopId, long paidOrderCount, long paidSalesCents,
            long pendingShipmentCount, long pendingAfterSaleDecisionCount,
            long refundingAfterSaleCount) {
    }
}
