package com.frostloom.market.catalog;

import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.Map;

/** A merchant's request to add one sellable variant to an existing product. */
public record ProductVariantCommand(
        String variantKey,
        String name,
        String spec,
        Map<String, String> attributes,
        long priceCents,
        int sortOrder) {

    public ProductVariantCommand {
        variantKey = variantKey == null || variantKey.isBlank() ? null : variantKey.trim();
        name = name == null ? "" : name.trim();
        if (name.isEmpty()) {
            throw new IllegalArgumentException("variant name must not be blank");
        }
        if (name.length() > 128) {
            throw new IllegalArgumentException("variant name must be at most 128 characters");
        }
        spec = spec == null ? "" : spec.trim();
        if (spec.length() > 255) {
            throw new IllegalArgumentException("variant spec must be at most 255 characters");
        }
        if (priceCents < 0) {
            throw new IllegalArgumentException("variant price must not be negative");
        }
        attributes = attributes == null ? Map.of()
                : Collections.unmodifiableMap(new LinkedHashMap<>(attributes));
    }
}
