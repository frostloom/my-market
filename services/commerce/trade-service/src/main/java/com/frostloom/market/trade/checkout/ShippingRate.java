package com.frostloom.market.trade.checkout;

/**
 * The shipping this release charges.
 *
 * <p>There is no carrier rate table yet. One flat fee is honest and explicit:
 * it is the amount the checkout preview shows and the buyer agrees to, and the
 * cart view quotes the same number so the page does not change its mind at the
 * preview. A real rate table replaces this class, not the checkout.
 */
public final class ShippingRate {

    /** The only shipping method this release offers. */
    public static final String METHOD = "flat";

    /** Eight yuan, in fen. */
    public static final long FLAT_FEE_CENTS = 800L;

    private ShippingRate() {
    }

    /** The selection a client gets when it does not name one. */
    public static ShippingSelection standard() {
        return new ShippingSelection(METHOD, FLAT_FEE_CENTS);
    }
}
