package com.frostloom.market.trade.checkout;

import com.frostloom.market.trade.order.ShippingAddress;
import java.time.Instant;
import java.util.List;
import java.util.Map;

/**
 * What confirm needs to know about a preview that was shown earlier.
 *
 * <p>It is stored rather than kept in memory so a preview survives a restart
 * and can be confirmed by a different instance than the one that built it —
 * a buyer's payment retry routinely lands on another pod.
 *
 * <p>The lines are stored too, not only their plan references: confirm must be
 * able to compare what the buyer saw with the live offers, and the preview's
 * hash is what that comparison is against. The coupons are stored with it
 * because confirm must lock exactly the coupons the discount was computed from:
 * a coupon added between preview and confirm would change the price the buyer
 * agreed to.
 */
public record PreviewSnapshot(
        String subjectId,
        long cartVersion,
        String hash,
        long quoteVersion,
        ShippingSelection shipping,
        Instant expiresAt,
        Map<Long, String> planRefs,
        List<PreviewLine> lines,
        List<PreviewMerchantOrder> merchantOrders,
        long discountCents,
        List<Long> couponIds,
        ShippingAddress shippingAddress) {

    /** Preserves the original snapshot shape when no shipping address was chosen. */
    public PreviewSnapshot(String subjectId, long cartVersion, String hash, long quoteVersion,
            ShippingSelection shipping, Instant expiresAt, Map<Long, String> planRefs,
            List<PreviewLine> lines, List<PreviewMerchantOrder> merchantOrders,
            long discountCents, List<Long> couponIds) {
        this(subjectId, cartVersion, hash, quoteVersion, shipping, expiresAt, planRefs, lines,
                merchantOrders, discountCents, couponIds, null);
    }

    public PreviewSnapshot {
        // A physical SKU has no entitlement plan, so the value is legitimately
        // null; Map.copyOf would reject it. A plain unmodifiable copy keeps the
        // "no plan" case expressible.
        planRefs = java.util.Collections.unmodifiableMap(new java.util.LinkedHashMap<>(planRefs));
        lines = List.copyOf(lines);
        merchantOrders = List.copyOf(merchantOrders);
        couponIds = List.copyOf(couponIds);
        if (quoteVersion <= 0) {
            throw new IllegalArgumentException("a preview needs the quote version it bound to");
        }
        if (discountCents < 0) {
            throw new IllegalArgumentException("a discount cannot be negative");
        }
    }
}
