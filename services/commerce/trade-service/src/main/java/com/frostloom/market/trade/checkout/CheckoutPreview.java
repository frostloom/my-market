package com.frostloom.market.trade.checkout;

import com.frostloom.market.trade.order.ShippingAddress;
import java.time.Instant;
import java.util.List;

/**
 * A preview is the buyer's view of what they are about to buy, frozen long
 * enough for them to pay.
 *
 * <p>{@code hash} covers the offers, the shipping choice and the coupons, not
 * the preview id: confirming re-reads the live offer and compares its hash with
 * this one, so a price that moved — or a coupon that stopped being usable —
 * between preview and confirm is a refusal rather than a silent charge at the
 * new terms.
 *
 * <p>{@code payableCents} is already net of {@code discountCents}. The lines
 * carry the same discount spread across them, so a refund computed from a
 * line's allocation never returns more than the buyer paid.
 */
public record CheckoutPreview(
        long previewId,
        String hash,
        long payableCents,
        long discountCents,
        List<Long> couponIds,
        List<PreviewLine> lines,
        List<PreviewMerchantOrder> merchantOrders,
        Instant expiresAt,
        ShippingAddress shippingAddress) {

    public CheckoutPreview(long previewId, String hash, long payableCents, long discountCents,
            List<Long> couponIds, List<PreviewLine> lines,
            List<PreviewMerchantOrder> merchantOrders, Instant expiresAt) {
        this(previewId, hash, payableCents, discountCents, couponIds, lines, merchantOrders,
                expiresAt, null);
    }

    public CheckoutPreview {
        couponIds = List.copyOf(couponIds);
        lines = List.copyOf(lines);
        merchantOrders = List.copyOf(merchantOrders);
    }
}
