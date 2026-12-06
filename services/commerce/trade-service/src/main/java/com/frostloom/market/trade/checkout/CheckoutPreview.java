package com.frostloom.market.trade.checkout;

import java.util.List;

/**
 * A preview is the buyer's view of what they are about to buy, frozen long
 * enough for them to pay.
 *
 * <p>{@code hash} covers the offers and the shipping choice, not the preview
 * id: confirming re-reads the live offer and compares its hash with this one,
 * so a price that moved between preview and confirm is a refusal rather than a
 * silent charge at the new price.
 */
public record CheckoutPreview(
        long previewId,
        String hash,
        long payableCents,
        List<PreviewLine> lines,
        List<PreviewMerchantOrder> merchantOrders,
        java.time.Instant expiresAt) {

    public CheckoutPreview {
        lines = List.copyOf(lines);
        merchantOrders = List.copyOf(merchantOrders);
    }
}
