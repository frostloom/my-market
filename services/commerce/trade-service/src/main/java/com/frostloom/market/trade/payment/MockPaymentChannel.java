package com.frostloom.market.trade.payment;

import java.util.HashMap;
import java.util.Map;

/** Process-local payment channel used only for local verification. */
public final class MockPaymentChannel implements PaymentChannel {

    private final Map<String, Long> amounts = new HashMap<>();
    private final Map<String, Instruction> instructions = new HashMap<>();

    @Override
    public synchronized Instruction create(long tradeId, long amountCents, String paymentRef) {
        if (tradeId <= 0 || amountCents <= 0 || paymentRef == null || paymentRef.isBlank()) {
            throw new IllegalArgumentException("payment trade, amount and reference must be positive");
        }
        Long existingAmount = amounts.get(paymentRef);
        if (existingAmount != null && existingAmount != amountCents) {
            throw new PaymentChannelRefusalException(
                    "mock payment reference " + paymentRef + " has a different amount");
        }
        Instruction existing = instructions.get(paymentRef);
        if (existing != null) {
            return existing;
        }
        Instruction created = new Instruction("mock", "MOCK-PAY-" + tradeId,
                "mock://pay/" + tradeId);
        amounts.put(paymentRef, amountCents);
        instructions.put(paymentRef, created);
        return created;
    }
}
