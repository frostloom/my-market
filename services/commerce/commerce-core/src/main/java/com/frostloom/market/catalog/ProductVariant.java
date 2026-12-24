package com.frostloom.market.catalog;

import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.Map;

/**
 * One sellable SKU of a product.
 *
 * <p>The default SKU reuses the product id as its SKU id so legacy price and
 * inventory rows remain attached; additional variants carry generated SKU ids.
 */
public record ProductVariant(
        long skuId,
        long productId,
        String variantKey,
        String name,
        String spec,
        Map<String, String> attributes,
        int sortOrder) {

    public ProductVariant {
        attributes = attributes == null ? Map.of()
                : Collections.unmodifiableMap(new LinkedHashMap<>(attributes));
        name = name == null ? "" : name.trim();
        spec = spec == null ? "" : spec.trim();
        variantKey = variantKey == null || variantKey.isBlank() ? "default" : variantKey.trim();
    }
}
