package com.frostloom.market.trade.payment;

/**
 * The outbound payment channel: creates the provider-side payment for an
 * already-opened attempt.
 *
 * <p>The attempt id and amount are allocated by the payment domain before the
 * channel is called; settlement still arrives only through the signed provider
 * callback. Replaying the same payment reference asks the provider for the
 * same payment instead of creating a second one.
 */
public interface PaymentChannel {

    /**
     * Creates (or replays) the provider payment for a trade attempt.
     *
     * @param tradeId attempt id allocated by the payment domain
     * @param amountCents agreed payable amount
     * @param paymentRef stable idempotency reference for this attempt
     */
    Instruction create(long tradeId, long amountCents, String paymentRef);

    /** What the buyer uses to complete the provider payment. */
    record Instruction(String provider, String providerTradeNo, String payUrl) {

        /** No outbound provider instruction was created. */
        public static Instruction none() {
            return new Instruction(null, null, null);
        }
    }

    /** Callback-only channel: no outbound provider request is made. */
    static PaymentChannel none() {
        return (tradeId, amountCents, paymentRef) -> Instruction.none();
    }
}
