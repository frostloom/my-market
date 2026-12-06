package com.frostloom.market.pricing;

import com.frostloom.market.catalog.Money;

/**
 * Publishes SKU prices under optimistic concurrency.
 *
 * <p>Pricing is its own authority: a price change is a new version, not an
 * overwrite. Two publishers who both read version N must not both succeed, or
 * the later write silently erases the earlier one and no record of the conflict
 * survives.
 */
public final class PriceBook {

    private final PriceRepository prices;

    public PriceBook(PriceRepository prices) {
        this.prices = prices;
    }

    public long publish(long skuId, Money money, long expectedVersion) {
        if (skuId <= 0) {
            throw new IllegalArgumentException("skuId must be positive");
        }
        return prices.publish(skuId, money.cents(), expectedVersion);
    }
}
