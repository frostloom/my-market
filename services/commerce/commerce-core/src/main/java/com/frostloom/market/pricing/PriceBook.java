package com.frostloom.market.pricing;

import com.frostloom.market.catalog.Money;
import java.util.Optional;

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

    /**
     * The price as it stands, or empty when nothing has been published.
     *
     * <p>Read back rather than remembered: a screen that shows a price is
     * showing what a buyer would be charged, and that is a fact about the
     * store, not about the request that created it.
     */
    public Optional<PricePoint> current(long skuId) {
        return prices.priceOf(skuId).map(cents -> new PricePoint(cents, prices.currentVersion(skuId)));
    }

    /** An amount and the version the next edit must name. */
    public record PricePoint(long cents, long version) {

        /** A SKU with no published price: not an offer yet. */
        public static final PricePoint UNPRICED = new PricePoint(0L, 0L);
    }
}
