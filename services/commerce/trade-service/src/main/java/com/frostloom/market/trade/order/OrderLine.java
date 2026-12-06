package com.frostloom.market.trade.order;

/**
 * One order line, with the immutable allocation it carries.
 *
 * <p>Every amount here is a snapshot taken at confirm. A refund is computed
 * from {@code allocatedCents}, never from the current price, so a later price
 * change cannot make a refund worth more or less than what was paid.
 */
public record OrderLine(
        long lineId,
        long skuId,
        long productId,
        long shopId,
        long quantity,
        long unitPriceCents,
        long allocatedCents,
        String entitlementPlanRef,
        long beneficiaryWorkspaceId) {
}
