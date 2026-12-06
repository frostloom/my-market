package com.frostloom.market.catalog;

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
        long version) {
}
