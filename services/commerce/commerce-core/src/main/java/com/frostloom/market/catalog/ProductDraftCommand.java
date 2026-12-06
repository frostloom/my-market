package com.frostloom.market.catalog;

/**
 * A product draft, as submitted by a shop member.
 *
 * @param aiProduct whether buying this grants an AI entitlement
 * @param entitlementPlanRef the Billing plan an AI product grants; required
 *     exactly when {@code aiProduct} is true
 */
public record ProductDraftCommand(
        String name, String spec, boolean aiProduct, String entitlementPlanRef) {

    public ProductDraftCommand {
        if (name == null || name.isBlank()) {
            throw new IllegalArgumentException("name must not be blank");
        }
    }
}
