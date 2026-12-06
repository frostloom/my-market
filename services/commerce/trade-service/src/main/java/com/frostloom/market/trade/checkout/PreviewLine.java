package com.frostloom.market.trade.checkout;

import com.frostloom.market.catalog.EntitlementKind;

/** A line as it appears in a preview, with its allocated amount. */
public record PreviewLine(
        long lineId,
        long skuId,
        long productId,
        long shopId,
        long quantity,
        long unitPriceCents,
        long allocatedCents,
        String entitlementPlanRef,
        EntitlementKind entitlementKind,
        long beneficiaryWorkspaceId) {
}
