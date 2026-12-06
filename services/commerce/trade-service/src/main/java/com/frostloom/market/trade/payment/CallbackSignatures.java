package com.frostloom.market.trade.payment;

import java.security.GeneralSecurityException;
import java.util.HexFormat;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;

/**
 * The provider callback's signature check.
 *
 * <p>The callback is the one business path with no user token — a payment
 * provider has no platform account — so the signature <em>is</em> the trust
 * boundary. Without it, anyone who can reach the port can settle any pending
 * order: the handler compares the amount in the body against the stored
 * attempt, so a forged callback naming a real trade id and its amount moves the
 * money without any money moving.
 *
 * <p>The scheme is the one the Go BFF already uses for the same endpoint:
 * {@code hex(HMAC-SHA256(secret, rawBody))} in the {@code X-Signature} header,
 * compared in constant time. The raw bytes are what is signed, so the check
 * happens before the body is parsed — a body that verifies but does not parse
 * is a provider bug, not a security one.
 *
 * <p>A blank secret does not disable the check; it makes every callback fail.
 * A deployment that forgot the secret must not silently accept unsigned
 * settlements.
 */
public final class CallbackSignatures {

    /** The header the provider signs. */
    public static final String HEADER = "X-Signature";

    private static final String ALGORITHM = "HmacSHA256";

    private final byte[] secret;
    private final boolean refuseAll;

    /**
     * A checker over the shared secret.
     *
     * @throws IllegalArgumentException if the secret is null or empty — an
     *     empty secret would make every signature trivially forgeable
     */
    public CallbackSignatures(byte[] secret) {
        if (secret == null || secret.length == 0) {
            throw new IllegalArgumentException("a callback secret is required");
        }
        this.secret = secret.clone();
        this.refuseAll = false;
    }

    private CallbackSignatures() {
        this.secret = new byte[0];
        this.refuseAll = true;
    }

    /**
     * A checker that refuses everything, for a deployment with no secret.
     *
     * <p>It exists so the endpoint can still be reached and refused explicitly
     * (a clear 401 the provider can log) instead of the context failing to
     * start and the reason being buried in a stack trace.
     */
    public static CallbackSignatures disabled() {
        return new CallbackSignatures();
    }

    /**
     * Whether the signature is the HMAC of exactly these bytes.
     *
     * <p>{@code MessageDigest.isEqual} is the constant-time comparison; a
     * short-circuiting {@code equals} would leak the expected prefix to a
     * caller who can time the response.
     */
    public boolean verify(byte[] body, String signature) {
        if (refuseAll || body == null || signature == null || signature.isBlank()) {
            return false;
        }
        byte[] claimed;
        try {
            claimed = HexFormat.of().parseHex(signature.trim());
        } catch (IllegalArgumentException notHex) {
            return false;
        }
        return java.security.MessageDigest.isEqual(expected(body), claimed);
    }

    private byte[] expected(byte[] body) {
        try {
            Mac mac = Mac.getInstance(ALGORITHM);
            mac.init(new SecretKeySpec(secret, ALGORITHM));
            return mac.doFinal(body);
        } catch (GeneralSecurityException impossible) {
            throw new IllegalStateException(ALGORITHM + " is not available", impossible);
        }
    }
}
