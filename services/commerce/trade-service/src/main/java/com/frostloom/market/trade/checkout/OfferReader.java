package com.frostloom.market.trade.checkout;

import com.frostloom.market.catalog.SellableOfferSnapshot;
import java.util.List;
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

    /**
     * Every offer a buyer can buy now, for the catalogue page.
     *
     * <p>A default of empty rather than an abstract method: the cart and the
     * preview never need the list, so an implementation that only answers
     * per-SKU (a fake) must not be forced to invent one. The JDBC reader
     * answers it; a reader that cannot says so by returning nothing.
     */
    default List<CatalogueEntry> sellable() {
        return List.of();
    }

    /**
     * One catalogue row: the offer plus what the page needs to render it.
     *
     * <p>The shop is part of the row because the cart line records it: a
     * client that adds from this list has the shop id without a second call.
     */
    record CatalogueEntry(long productId, long skuId, long shopId, String name, long priceCents) {
    }
}
