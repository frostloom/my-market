package com.frostloom.market.trade.messaging.outbox;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;

/** Builds outbox events with ids that are stable for the same logical event. */
public final class OutboxPublisher {

    private OutboxPublisher() {
    }

    /**
     * The id of the event that type X happened to aggregate Y.
     *
     * <p>Deterministic on purpose: a re-send must reproduce the id, so a
     * consumer can deduplicate on it even when the first send's outcome is
     * unknown.
     */
    public static String eventId(String eventType, String aggregateRef) {
        try {
            byte[] digest = MessageDigest.getInstance("SHA-256")
                    .digest((eventType + "|" + aggregateRef).getBytes(StandardCharsets.UTF_8));
            StringBuilder hex = new StringBuilder();
            for (byte b : digest) {
                hex.append(String.format("%02x", b));
            }
            return hex.toString();
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException("SHA-256 is required by the JDK", e);
        }
    }

    public static OutboxEvent fulfilmentDue(long tradeId) {
        return new OutboxEvent(eventId("FULFILLMENT_DUE", "trade:" + tradeId),
                "FULFILLMENT_DUE", tradeId, "{\"tradeId\":" + tradeId + "}", "PENDING");
    }

    public static OutboxEvent refundRequired(long tradeId) {
        return new OutboxEvent(eventId("REFUND_REQUIRED", "trade:" + tradeId),
                "REFUND_REQUIRED", tradeId, "{\"tradeId\":" + tradeId + "}", "PENDING");
    }

    public static OutboxEvent seckillFulfillmentDue(long orderId, String reservationId) {
        return new OutboxEvent(eventId("SECKILL_FULFILLMENT_DUE", "seckill:" + reservationId),
                "SECKILL_FULFILLMENT_DUE", orderId,
                "{\"orderId\":" + orderId + ",\"reservationId\":\"" + reservationId + "\"}",
                "PENDING");
    }

    public static OutboxEvent seckillRefundRequired(long orderId, String reservationId) {
        return new OutboxEvent(eventId("SECKILL_REFUND_REQUIRED", "seckill:" + reservationId),
                "SECKILL_REFUND_REQUIRED", orderId,
                "{\"orderId\":" + orderId + ",\"reservationId\":\"" + reservationId + "\"}",
                "PENDING");
    }

    public static OutboxEvent seckillRefundRequested(long orderId, String reservationId,
            String refundRef, long amountCents) {
        return new OutboxEvent(eventId("SECKILL_REFUND_REQUESTED", refundRef),
                "SECKILL_REFUND_REQUESTED", orderId,
                "{\"orderId\":" + orderId + ",\"reservationId\":\"" + reservationId
                        + "\",\"refundRef\":\"" + refundRef + "\",\"amountCents\":"
                        + amountCents + "}", "PENDING");
    }
}
