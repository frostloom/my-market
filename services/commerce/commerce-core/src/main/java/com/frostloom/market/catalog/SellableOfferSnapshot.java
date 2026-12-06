package com.frostloom.market.catalog;

/**
 * An immutable offer, copied into an order at checkout.
 *
 * <p>Every field is a value, not a reference: the order keeps this and never
 * re-reads the product or the price, so a later price change cannot alter what
 * the buyer agreed to pay or what a refund is computed from.
 */
public record SellableOfferSnapshot(
        long productId, long skuId, long priceCents, String entitlementPlanRef) {
}
