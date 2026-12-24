package com.frostloom.market.trade.checkout;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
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

    /** The SKUs offered by one product, default first; empty for fakes that predate variants. */
    default List<CatalogueVariant> variantsFor(long productId) {
        return List.of();
    }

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
     * One sellable offer by product id, for the product detail page.
     *
     * <p>The default scans {@link #sellable()}; the JDBC reader overrides it
     * with a targeted lookup.
     */
    default Optional<CatalogueEntry> sellable(long productId) {
        return sellable().stream().filter(entry -> entry.productId() == productId).findFirst();
    }

    /** One sellable SKU of a product: its display label, latest price and stock. */
    record CatalogueVariant(long skuId, String name, String spec, Map<String, String> attributes,
            long priceCents, long priceVersion, long availableStock, int sortOrder) {
        public CatalogueVariant {
            attributes = attributes == null ? Map.of()
                    : Collections.unmodifiableMap(new LinkedHashMap<>(attributes));
        }
    }

    /**
     * One catalogue row: the offer plus what the list and detail pages need to
     * render it.
     *
     * <p>The shop is part of the row because the cart line records it and the
     * shop page shows its label. The spec, entitlement fields, price version and
     * available stock are read from the same published offer rule; a value that
     * is absent in storage is represented as an empty string or zero rather than
     * omitted from the shape.
     */
    record CatalogueEntry(long productId, long skuId, long shopId, long merchantId,
            String shopName, String name,
            String spec, boolean aiProduct, EntitlementKind entitlementKind,
            String entitlementPlanRef, long priceCents, long priceVersion, long availableStock,
            long productVersion, List<String> images, Map<String, String> attributes,
            String category) {

        public CatalogueEntry {
            images = images == null ? List.of() : List.copyOf(images);
            attributes = attributes == null ? Map.of()
                    : Collections.unmodifiableMap(new LinkedHashMap<>(attributes));
            category = category == null || category.isBlank() ? "精选" : category.trim();
        }

        public CatalogueEntry(long productId, long skuId, long shopId, long merchantId,
                String shopName, String name, String spec, boolean aiProduct,
                EntitlementKind entitlementKind, String entitlementPlanRef, long priceCents,
                long priceVersion, long availableStock, long productVersion) {
            this(productId, skuId, shopId, merchantId, shopName, name, spec, aiProduct,
                    entitlementKind, entitlementPlanRef, priceCents, priceVersion, availableStock,
                    productVersion, List.of(), Map.of(), "精选");
        }

        public CatalogueEntry(long productId, long skuId, long shopId, long merchantId,
                String shopName, String name, String spec, boolean aiProduct,
                EntitlementKind entitlementKind, String entitlementPlanRef, long priceCents,
                long priceVersion, long availableStock, long productVersion, List<String> images,
                Map<String, String> attributes) {
            this(productId, skuId, shopId, merchantId, shopName, name, spec, aiProduct,
                    entitlementKind, entitlementPlanRef, priceCents, priceVersion, availableStock,
                    productVersion, images, attributes, "精选");
        }
    }
}
