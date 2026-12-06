package com.frostloom.market.pricing;

import java.util.Optional;

/** Persistence port for per-SKU price versions. */
public interface PriceRepository {

    long currentVersion(long skuId);

    /**
     * Publishes a new price only while the SKU is still at {@code expectedVersion}.
     *
     * @throws com.frostloom.market.merchant.OptimisticLockException if it is not
     */
    long publish(long skuId, long priceCents, long expectedVersion);

    Optional<Long> priceOf(long skuId);
}
