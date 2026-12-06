package com.frostloom.market.trade.payment;

/**
 * The provider's callback did not carry a valid signature.
 *
 * <p>Separate from a plain {@link IllegalArgumentException} because the
 * response differs: a malformed buyer request is a 400 the buyer can fix, while
 * a callback that fails verification is a 401 — the caller presented no valid
 * credential, and the provider's retry loop should log it as such.
 */
public class InvalidCallbackSignatureException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public InvalidCallbackSignatureException(String message) {
        super(message);
    }
}
