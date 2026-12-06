package com.frostloom.market.trade.checkout;

/**
 * The preview no longer describes what the buyer would actually get.
 *
 * <p>Raised when the cart, a price or the preview's own age moved between
 * preview and confirm. The buyer must look again; charging either the old or
 * the new total without their agreement is the failure this prevents.
 */
public class PreviewStaleException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public PreviewStaleException(String message) {
        super(message);
    }
}
