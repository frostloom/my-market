package com.frostloom.market.trade.analytics;

import com.frostloom.market.trade.order.Checkout;
import java.time.Instant;

/**
 * The commerce facts the trade transaction boundary commits alongside its
 * state.
 *
 * <p>Implementations write into the analytics outbox on the caller's
 * connection; the no-op implementation keeps unit tests and deployments
 * without analytics plumbing free of a database.
 */
public interface TradeFactRecorder {

    void checkoutConfirmed(Checkout checkout, String buyerSubjectId, Instant occurredAt,
            Instant paymentDeadline);

    void paymentSucceeded(long checkoutId, long paymentAttemptId, String buyerSubjectId,
            long paidAmountMinor, String currency, boolean validCheckoutPayment,
            Instant occurredAt);

    void refundSucceeded(long refundId, long merchantOrderId, int lineNo, long checkoutId,
            String buyerSubjectId, long shopId, long productId, int refundedQuantity,
            long refundMinor, String refundKind, Instant occurredAt);

    /**
     * Records FulfillmentCompleted for every merchant order in the finished
     * group once all its units are delivered or excluded (cancelled/failed).
     */
    void fulfillmentCompleted(long taskId, Instant occurredAt);

    static TradeFactRecorder none() {
        return new TradeFactRecorder() {
            @Override
            public void checkoutConfirmed(Checkout checkout, String buyerSubjectId,
                    Instant occurredAt, Instant paymentDeadline) {
            }

            @Override
            public void paymentSucceeded(long checkoutId, long paymentAttemptId,
                    String buyerSubjectId, long paidAmountMinor, String currency,
                    boolean validCheckoutPayment, Instant occurredAt) {
            }

            @Override
            public void refundSucceeded(long refundId, long merchantOrderId, int lineNo,
                    long checkoutId, String buyerSubjectId, long shopId, long productId,
                    int refundedQuantity, long refundMinor, String refundKind,
                    Instant occurredAt) {
            }

            @Override
            public void fulfillmentCompleted(long taskId, Instant occurredAt) {
            }
        };
    }
}
