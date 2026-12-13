package com.frostloom.market.trade.seckill;

import java.time.Clock;
import java.util.Optional;

/**
 * Opens and settles the one payment attempt allowed for a seckill reservation.
 *
 * <p>The buyer tenant and amount come from the accepted reservation, never
 * from a caller-supplied quote. The store performs the state transition under
 * a row lock; this service supplies the cross-cutting checks and the clock.
 */
public final class SeckillPaymentService {

    private final SeckillPaymentRepository payments;
    private final Clock clock;

    public SeckillPaymentService(SeckillPaymentRepository payments, Clock clock) {
        this.payments = payments;
        this.clock = clock;
    }

    public SeckillPaymentStart beginPayment(String reservationId, long tenantId, String provider,
            long amountCents) {
        SeckillPaymentOrder order = requireOrder(reservationId);
        if (order.tenantId() != tenantId) {
            throw new IllegalStateException("reservation " + reservationId
                    + " does not belong to tenant " + tenantId);
        }
        if (!"PENDING_PAYMENT".equals(order.status())) {
            throw new IllegalStateException("reservation " + reservationId
                    + " is no longer awaiting payment");
        }
        if (order.payableCents() != amountCents) {
            throw new IllegalArgumentException("payment amount " + amountCents
                    + " does not match reservation amount " + order.payableCents());
        }
        return payments.beginPayment(reservationId, tenantId, provider, amountCents);
    }

    public SeckillPaymentResult handleCallback(long tenantId, String reservationId, String provider,
            String providerTradeNo, long amountCents, boolean paid, boolean signatureVerified) {
        SeckillPaymentOrder order = requireOrder(reservationId);
        if (order.tenantId() != tenantId) {
            throw new IllegalStateException("reservation " + reservationId
                    + " does not belong to tenant " + tenantId);
        }
        SeckillPaymentAttempt attempt = payments.findPaymentAttempt(reservationId)
                .orElseThrow(() -> new IllegalStateException(
                        "reservation " + reservationId + " has no payment attempt"));
        if (!attempt.tradeNo().equals(providerTradeNo)
                || !attempt.provider().equals(provider)
                || attempt.amountCents() != amountCents) {
            throw new IllegalArgumentException("callback does not match the reservation payment");
        }
        if (!paid) {
            payments.failPayment(reservationId, providerTradeNo, signatureVerified);
            return new SeckillPaymentResult(switch (order.status()) {
                case "PAID" -> "paid";
                case "CLOSED" -> "closed";
                default -> "created";
            }, "");
        }
        return payments.settlePayment(reservationId, provider, providerTradeNo, amountCents,
                signatureVerified, clock.instant());
    }

    public Optional<SeckillPaymentOrder> findOrder(String reservationId) {
        return payments.findPaymentOrder(reservationId);
    }

    public SeckillRefundResult refund(String reservationId, long tenantId) {
        SeckillPaymentOrder order = requireOrder(reservationId);
        if (order.tenantId() != tenantId) {
            throw new IllegalStateException("reservation " + reservationId
                    + " does not belong to tenant " + tenantId);
        }
        return payments.requestRefund(reservationId, tenantId);
    }

    public SeckillOrderPage listOrders(long tenantId, String cursor, int pageSize) {
        int limit = pageSize <= 0 ? 20 : Math.min(pageSize, 50);
        return payments.listOrders(tenantId, cursor, limit);
    }

    private SeckillPaymentOrder requireOrder(String reservationId) {
        Optional<SeckillPaymentOrder> order = payments.findPaymentOrder(reservationId);
        return order.orElseThrow(() -> new IllegalArgumentException(
                "no seckill reservation " + reservationId));
    }
}
