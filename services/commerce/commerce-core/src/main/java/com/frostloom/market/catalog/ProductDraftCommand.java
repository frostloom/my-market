package com.frostloom.market.catalog;

/**
 * A product draft, as submitted by a shop member.
 *
 * @param aiProduct whether buying this grants an AI entitlement
 * @param entitlementPlanRef the Billing plan an AI product grants; required
 *     exactly when {@code aiProduct} is true
 * @param entitlementKind whether the product grants a one-off credit or
 *     activates a subscription; {@link EntitlementKind#NONE} for physical goods
 */
public record ProductDraftCommand(
        String name, String spec, boolean aiProduct, String entitlementPlanRef,
        EntitlementKind entitlementKind) {

    public ProductDraftCommand {
        if (name == null || name.isBlank()) {
            throw new IllegalArgumentException("name must not be blank");
        }
        if (entitlementKind == null) {
            entitlementKind = EntitlementKind.NONE;
        }
        if (aiProduct == (entitlementKind == EntitlementKind.NONE)) {
            throw new IllegalArgumentException(
                    "an AI product grants an entitlement and a physical product does not");
        }
    }
}
