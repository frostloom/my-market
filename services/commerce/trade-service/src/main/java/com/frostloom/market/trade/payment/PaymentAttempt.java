package com.frostloom.market.trade.payment;

/** A payment attempt for one checkout. */
public record PaymentAttempt(
        long tradeId,
        long checkoutId,
        String subjectId,
        long amountCents,
        long quoteVersion,
        String provider,
        String status,
        long version) {

    public PaymentAttempt withStatus(String newStatus) {
        return new PaymentAttempt(tradeId, checkoutId, subjectId, amountCents, quoteVersion,
                provider, newStatus, version + 1);
    }

    public PaymentAttempt withProvider(String newProvider) {
        return new PaymentAttempt(tradeId, checkoutId, subjectId, amountCents, quoteVersion,
                newProvider, status, version);
    }
}
