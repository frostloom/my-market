package com.frostloom.market.catalog;

import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/** A product row. */
public record Product(
        long id,
        long shopId,
        String name,
        String spec,
        boolean aiProduct,
        String entitlementPlanRef,
        EntitlementKind entitlementKind,
        ProductStatus status,
        long version,
        List<String> images,
        Map<String, String> attributes) {

    public Product {
        images = images == null ? List.of() : List.copyOf(images);
        attributes = attributes == null ? Map.of()
                : Collections.unmodifiableMap(new LinkedHashMap<>(attributes));
    }

    /** A product without detail media or attributes. */
    public Product(long id, long shopId, String name, String spec, boolean aiProduct,
            String entitlementPlanRef, EntitlementKind entitlementKind, ProductStatus status,
            long version) {
        this(id, shopId, name, spec, aiProduct, entitlementPlanRef, entitlementKind, status,
                version, List.of(), Map.of());
    }
}
