package com.frostloom.market.content;

import java.util.List;

/** Published product cards for storefront columns. */
public interface ContentProductReader {

    List<ProductCard> cards(List<Long> productIds);

    record ProductCard(long productId, long shopId, long merchantId, String shopName,
            String name, String spec, boolean aiProduct, String entitlementKind,
            String entitlementPlanRef, long priceCents, long priceVersion, long productVersion) {
    }
}
