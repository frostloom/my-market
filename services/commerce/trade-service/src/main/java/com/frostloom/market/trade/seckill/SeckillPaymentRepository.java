package com.frostloom.market.trade.seckill;

import java.time.Instant;
import java.util.Optional;

/** Persistence seam for the reservation payment state machine. */
public interface SeckillPaymentRepository {

    Optional<SeckillPaymentOrder> findPaymentOrder(String reservationId);

    Optional<SeckillPaymentAttempt> findPaymentAttempt(String reservationId);

    Optional<SeckillRefund> findRefund(String reservationId);

    SeckillOrderPage listOrders(long tenantId, String cursor, int limit);

    SeckillPaymentStart beginPayment(String reservationId, long tenantId, String provider,
            long amountCents);

    SeckillPaymentResult settlePayment(String reservationId, String provider,
            String providerTradeNo, long amountCents, boolean signatureVerified, Instant paidAt);

    void failPayment(String reservationId, String providerTradeNo, boolean signatureVerified);

    SeckillRefundResult requestRefund(String reservationId, long tenantId);
}
