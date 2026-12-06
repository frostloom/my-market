package com.frostloom.market.trade.payment;

import com.fasterxml.jackson.databind.ObjectMapper;
import java.io.IOException;

/**
 * The provider callback's body, after its signature has verified.
 *
 * <p>Kept out of the controller on purpose: the controller must not know the
 * provider's wire format, and the project's architecture rule forbids a
 * controller from depending on a mapper. Parsing lives here, behind the same
 * package as the signature check it always follows.
 */
public final class CallbackPayloads {

    private final ObjectMapper json;

    public CallbackPayloads(ObjectMapper json) {
        this.json = json;
    }

    /**
     * Reads a verified body.
     *
     * <p>A body that verified but does not parse is the provider's bug, not the
     * caller's credential problem, so it is a bad argument rather than a
     * signature refusal.
     */
    public CallbackPayload parse(byte[] body) {
        try {
            return json.readValue(body, CallbackPayload.class);
        } catch (IOException unreadable) {
            throw new IllegalArgumentException("the callback body is not the provider's shape",
                    unreadable);
        }
    }

    /** What the provider's callback says, once it is known to be the provider's. */
    public record CallbackPayload(String provider, long tradeId, long amountCents, String status) {
    }
}
