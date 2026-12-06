package com.frostloom.market.trade.checkout;

import com.frostloom.market.catalog.SellableOfferSnapshot;
import java.util.Optional;

/**
 * Reads the current sellable offer for a SKU, or empty when it is not sellable.
 *
 * <p>{@link #nameFor} exists for display only: the cart page shows a product
 * name, and the cart itself stores none. It is a default so an implementation
 * that only prices offers (a test fake, a future priced-only adapter) need not
 * answer; the caller falls back to naming the SKU.
 */
public interface OfferReader {

    Optional<SellableOfferSnapshot> offerFor(long skuId);

    /** The product's display name, when the reader can supply one. */
    default Optional<String> nameFor(long skuId) {
        return Optional.empty();
    }
}
