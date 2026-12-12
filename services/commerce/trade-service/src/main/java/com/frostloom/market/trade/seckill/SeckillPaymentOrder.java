package com.frostloom.market.trade.seckill;

import java.time.Instant;

/** The immutable order facts a seckill payment and fulfilment decision needs. */
public record SeckillPaymentOrder(
        long orderId,
        String reservationId,
        long tenantId,
        long allocationId,
        long skuId,
        long quantity,
        long unitPriceCents,
        long faceValueCents,
        long bonusCents,
        int itemType,
        String status,
        boolean released,
        Instant createdAt,
        Instant paidAt,
        String closedReason,
        String fulfillmentState,
        Instant fulfilledAt) {

    public long payableCents() {
        return Math.multiplyExact(unitPriceCents, quantity);
    }
}
