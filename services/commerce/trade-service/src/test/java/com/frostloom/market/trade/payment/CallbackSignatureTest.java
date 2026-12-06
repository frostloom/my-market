package com.frostloom.market.trade.payment;

import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.nio.charset.StandardCharsets;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;
import org.junit.jupiter.api.Test;

/**
 * The provider callback's signature.
 *
 * <p>The callback is the one business path with no user token: a payment
 * provider has no platform account. That makes the signature the whole trust
 * boundary — without it, anyone who can reach the port can settle a pending
 * order at any amount, and the amount in the body is exactly what the service
 * compares against the stored attempt. The Go BFF has always required
 * {@code X-Signature}; this is the same rule on the Java side.
 *
 * <p>Each test names the production change that would make it fail.
 */
class CallbackSignatureTest {

    private static final byte[] SECRET =
            "0123456789abcdef0123456789abcdef".getBytes(StandardCharsets.US_ASCII);
    private static final String BODY =
            "{\"provider\":\"mock\",\"tradeId\":7,\"amountCents\":4780,\"status\":\"SUCCESS\"}";

    private final CallbackSignatures signatures = new CallbackSignatures(SECRET);

    /** Fails if a correct signature is refused — the provider could never settle. */
    @Test
    void aCorrectSignatureIsAccepted() {
        assertTrue(signatures.verify(BODY.getBytes(StandardCharsets.UTF_8), sign(BODY, SECRET)));
    }

    /**
     * Fails if the signature check is removed or made permissive. A forged
     * callback that names a real trade id would otherwise settle the order.
     */
    @Test
    void aForgedSignatureIsRefused() {
        String forged = sign(BODY.replace("4780", "1"), SECRET);
        assertFalse(signatures.verify(BODY.getBytes(StandardCharsets.UTF_8), forged));
    }

    /** Fails if a body tampered with after signing is accepted. */
    @Test
    void aTamperedBodyIsRefused() {
        String signature = sign(BODY, SECRET);
        String tampered = BODY.replace("4780", "1");
        assertFalse(signatures.verify(tampered.getBytes(StandardCharsets.UTF_8), signature));
    }

    /** Fails if an unsigned callback is accepted. */
    @Test
    void aMissingSignatureIsRefused() {
        assertFalse(signatures.verify(BODY.getBytes(StandardCharsets.UTF_8), null));
        assertFalse(signatures.verify(BODY.getBytes(StandardCharsets.UTF_8), ""));
    }

    /** Fails if a malformed header throws instead of refusing. */
    @Test
    void aMalformedSignatureIsRefused() {
        assertFalse(signatures.verify(BODY.getBytes(StandardCharsets.UTF_8), "not-hex"));
    }

    /**
     * Fails if the service is wired without a secret. A blank secret must be a
     * startup failure, not a signature that trivially matches.
     */
    @Test
    void aBlankSecretIsRefusedAtConstruction() {
        assertThrows(IllegalArgumentException.class, () -> new CallbackSignatures(new byte[0]));
        assertThrows(IllegalArgumentException.class, () -> new CallbackSignatures(null));
    }

    /** The hex HMAC the provider sends, for the tests' own payloads. */
    static String sign(String body, byte[] secret) {
        try {
            Mac mac = Mac.getInstance("HmacSHA256");
            mac.init(new SecretKeySpec(secret, "HmacSHA256"));
            return java.util.HexFormat.of().formatHex(mac.doFinal(body.getBytes(StandardCharsets.UTF_8)));
        } catch (java.security.GeneralSecurityException impossible) {
            throw new IllegalStateException(impossible);
        }
    }
}
