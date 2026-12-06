package com.frostloom.market.catalog;

/**
 * An immutable offer, copied into an order at checkout.
 *
 * <p>Every field is a value, not a reference: the order keeps this and never
 * re-reads the product or the price, so a later price change cannot alter what
 * the buyer agreed to pay or what a refund is computed from.
 */
public record SellableOfferSnapshot(
        long productId, long skuId, long priceCents, String entitlementPlanRef,
        EntitlementKind entitlementKind) {

    public SellableOfferSnapshot {
        if (entitlementKind == null) {
            entitlementKind = EntitlementKind.NONE;
        }
        if (entitlementKind != EntitlementKind.NONE
                && (entitlementPlanRef == null || entitlementPlanRef.isBlank())) {
            throw new IllegalArgumentException(
                    "an entitlement offer must name the plan it grants");
        }
    }
}
