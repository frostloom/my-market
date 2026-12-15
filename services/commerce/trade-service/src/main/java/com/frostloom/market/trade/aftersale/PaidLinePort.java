package com.frostloom.market.trade.aftersale;

import java.util.Optional;

/** Reads the paid line an after-sale is against. */
public interface PaidLinePort {

    Optional<Line> findLine(long lineId);

    /**
     * The line's confirm-time snapshot.
     *
     * @param paidCents the line's paid amount, never the live catalog price
     * @param kind      the fulfilment kind, or null for a physical line
     * @param tenantId  the Billing tenant, or 0 for a non-AI line
     */
    record Line(long lineId, String subjectId, long shopId, long quantity, long paidCents,
            String state, String kind, long tenantId,
            long checkoutId, long merchantOrderId, int lineNo, long productId) {

        public Line(long lineId, String subjectId, long shopId, long quantity, long paidCents,
                String state, String kind, long tenantId) {
            this(lineId, subjectId, shopId, quantity, paidCents, state, kind, tenantId,
                    0L, 0L, 0, 0L);
        }
    }
}
