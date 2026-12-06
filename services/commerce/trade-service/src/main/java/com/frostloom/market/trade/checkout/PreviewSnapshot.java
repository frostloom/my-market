package com.frostloom.market.trade.checkout;

import java.time.Instant;
import java.util.Map;

/**
 * What confirm needs to know about a preview that was shown earlier.
 *
 * <p>It is stored rather than kept in memory so a preview survives a restart
 * and can be confirmed by a different instance than the one that built it —
 * a buyer's payment retry routinely lands on another pod.
 */
public record PreviewSnapshot(
        String subjectId,
        long cartVersion,
        ShippingSelection shipping,
        Instant expiresAt,
        Map<Long, String> planRefs) {

    public PreviewSnapshot {
        // A physical SKU has no entitlement plan, so the value is legitimately
        // null; Map.copyOf would reject it. A plain unmodifiable copy keeps the
        // "no plan" case expressible.
        planRefs = java.util.Collections.unmodifiableMap(new java.util.LinkedHashMap<>(planRefs));
    }
}
