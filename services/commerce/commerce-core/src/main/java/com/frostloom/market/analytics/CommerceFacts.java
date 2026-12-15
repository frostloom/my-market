package com.frostloom.market.analytics;

import java.time.Instant;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/**
 * Builders for the commerce business facts named in the reviewed event
 * catalogue ({@code analytics/contracts/event-catalog.yaml}).
 *
 * <p>IDs are stable strings so the ClickHouse sink keeps them as text and the
 * Query API can join on them. Each builder fixes the topic, partition key,
 * domain owner and producer from the frozen Kafka binding; callers supply only
 * committed business values.
 */
public final class CommerceFacts {

    public static final String TRADE_TOPIC = "commerce.trade.facts.v1";
    public static final String MARKETING_TOPIC = "commerce.marketing.facts.v1";
    public static final String REVIEW_TOPIC = "commerce.review.facts.v1";
    public static final String MESSAGING_TOPIC = "commerce.messaging.facts.v1";
    public static final String PRODUCER_TRADE = "trade-service";
    public static final String PRODUCER_CORE = "commerce-core";
    public static final String VERSION = "v1";

    private CommerceFacts() {
    }

    /** One immutable order line as CheckoutConfirmed carries it. */
    public record CheckoutLine(int lineNo, long productId, long quantity, long paidAmountMinor,
            long fulfillmentGroupId) {
    }

    /** One delivered line as FulfillmentCompleted carries it. */
    public record DeliveredLine(int lineNo, long productId, long quantity,
            boolean reviewEligible) {
    }

    public static AnalyticsFact checkoutConfirmed(long checkoutId, long merchantOrderId,
            String buyerSubjectId, long shopId, long merchantId, Instant paymentDeadline,
            List<CheckoutLine> lines, Instant occurredAt) {
        if (lines == null || lines.isEmpty()) {
            throw new IllegalArgumentException("CheckoutConfirmed needs at least one line");
        }
        List<Map<String, Object>> encodedLines = new ArrayList<>(lines.size());
        long paidQuantity = 0;
        for (CheckoutLine line : lines) {
            Map<String, Object> encoded = new LinkedHashMap<>();
            encoded.put("line_no", line.lineNo());
            encoded.put("product_id", Long.toString(line.productId()));
            encoded.put("quantity", line.quantity());
            encoded.put("paid_amount_rmb_minor", line.paidAmountMinor());
            encoded.put("fulfillment_group_id", Long.toString(line.fulfillmentGroupId()));
            encodedLines.add(encoded);
            paidQuantity += line.quantity();
        }
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("checkout_id", Long.toString(checkoutId));
        payload.put("merchant_order_id", Long.toString(merchantOrderId));
        payload.put("buyer_subject_id", buyerSubjectId);
        payload.put("shop_id", Long.toString(shopId));
        payload.put("merchant_id", Long.toString(merchantId));
        payload.put("payment_deadline", paymentDeadline.toString());
        payload.put("paid_quantity", paidQuantity);
        payload.put("lines", encodedLines);
        return new AnalyticsFact(
                "CheckoutConfirmed:" + checkoutId + ":" + merchantOrderId,
                Long.toString(checkoutId),
                "checkout:" + checkoutId + ":merchant-order:" + merchantOrderId,
                "commerce/trade", "CheckoutConfirmed", occurredAt, PRODUCER_TRADE,
                Long.toString(checkoutId), VERSION, buyerSubjectId, payload,
                TRADE_TOPIC, Long.toString(checkoutId));
    }

    public static AnalyticsFact paymentSucceeded(long checkoutId, long paymentAttemptId,
            String buyerSubjectId, long paidAmountMinor, String currency,
            boolean validCheckoutPayment, Instant occurredAt) {
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("checkout_id", Long.toString(checkoutId));
        payload.put("payment_attempt_id", Long.toString(paymentAttemptId));
        payload.put("buyer_subject_id", buyerSubjectId);
        payload.put("paid_amount_rmb_minor", paidAmountMinor);
        payload.put("currency", currency);
        payload.put("valid_checkout_payment", validCheckoutPayment);
        return new AnalyticsFact(
                "PaymentSucceeded:" + paymentAttemptId,
                Long.toString(checkoutId),
                "payment-attempt:" + paymentAttemptId,
                "commerce/trade", "PaymentSucceeded", occurredAt, PRODUCER_TRADE,
                Long.toString(paymentAttemptId), VERSION, buyerSubjectId, payload,
                TRADE_TOPIC, Long.toString(checkoutId));
    }

    public static AnalyticsFact refundSucceeded(long refundId, long merchantOrderId, int lineNo,
            long checkoutId, String buyerSubjectId, long shopId, long productId,
            int refundedQuantity, long refundMinor, String refundKind, Instant occurredAt) {
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("refund_id", Long.toString(refundId));
        payload.put("merchant_order_id", Long.toString(merchantOrderId));
        payload.put("lineNo", lineNo);
        payload.put("checkout_id", Long.toString(checkoutId));
        payload.put("buyer_subject_id", buyerSubjectId);
        payload.put("shop_id", Long.toString(shopId));
        payload.put("product_id", Long.toString(productId));
        payload.put("refunded_quantity", refundedQuantity);
        payload.put("refund_rmb_minor", refundMinor);
        payload.put("refund_kind", refundKind);
        return new AnalyticsFact(
                "RefundSucceeded:" + refundId + ":" + merchantOrderId + ":" + lineNo,
                Long.toString(refundId),
                "refund:" + refundId + ":merchant-order:" + merchantOrderId + ":line:" + lineNo,
                "commerce/trade", "RefundSucceeded", occurredAt, PRODUCER_TRADE,
                Long.toString(refundId), VERSION, buyerSubjectId, payload,
                TRADE_TOPIC, Long.toString(checkoutId));
    }

    public static AnalyticsFact fulfillmentCompleted(long fulfillmentGroupId, long checkoutId,
            long merchantOrderId, String buyerSubjectId, long shopId, long merchantId,
            String fulfillmentKind, List<DeliveredLine> deliveredLines, Instant occurredAt) {
        if (deliveredLines == null || deliveredLines.isEmpty()) {
            throw new IllegalArgumentException("FulfillmentCompleted needs at least one line");
        }
        List<Map<String, Object>> encodedLines = new ArrayList<>(deliveredLines.size());
        for (DeliveredLine line : deliveredLines) {
            Map<String, Object> encoded = new LinkedHashMap<>();
            encoded.put("line_no", line.lineNo());
            encoded.put("product_id", Long.toString(line.productId()));
            encoded.put("quantity", line.quantity());
            encoded.put("review_eligible", line.reviewEligible());
            encodedLines.add(encoded);
        }
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("fulfillment_group_id", Long.toString(fulfillmentGroupId));
        payload.put("merchant_order_id", Long.toString(merchantOrderId));
        payload.put("buyer_subject_id", buyerSubjectId);
        payload.put("shop_id", Long.toString(shopId));
        payload.put("merchant_id", Long.toString(merchantId));
        payload.put("fulfillment_kind", fulfillmentKind);
        payload.put("delivered_lines", encodedLines);
        return new AnalyticsFact(
                "FulfillmentCompleted:" + fulfillmentGroupId + ":" + merchantOrderId,
                Long.toString(merchantOrderId),
                "fulfillment:" + fulfillmentGroupId + ":merchant-order:" + merchantOrderId,
                "commerce/trade", "FulfillmentCompleted", occurredAt, PRODUCER_TRADE,
                Long.toString(fulfillmentGroupId), VERSION, buyerSubjectId, payload,
                TRADE_TOPIC, Long.toString(checkoutId));
    }

    public static AnalyticsFact couponClaimed(long couponInstanceId, String subjectId,
            long couponTemplateId, long shopId, Instant occurredAt) {
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("subject_id", subjectId);
        payload.put("actor_key", subjectId);
        payload.put("coupon_instance_id", Long.toString(couponInstanceId));
        payload.put("coupon_template_id", Long.toString(couponTemplateId));
        payload.put("shop_id", Long.toString(shopId));
        return new AnalyticsFact(
                "CouponClaimed:" + couponInstanceId,
                Long.toString(couponInstanceId),
                "coupon-instance:" + couponInstanceId,
                "commerce/marketing", "CouponClaimed", occurredAt, PRODUCER_CORE,
                Long.toString(couponInstanceId), VERSION, subjectId, payload,
                MARKETING_TOPIC, Long.toString(couponInstanceId));
    }

    public static AnalyticsFact couponRedeemed(long couponInstanceId, String subjectId,
            long checkoutId, long couponTemplateId, long shopId, long discountMinor,
            Instant occurredAt) {
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("subject_id", subjectId);
        payload.put("coupon_instance_id", Long.toString(couponInstanceId));
        payload.put("checkout_id", Long.toString(checkoutId));
        payload.put("coupon_template_id", Long.toString(couponTemplateId));
        payload.put("shop_id", Long.toString(shopId));
        payload.put("discount_rmb_minor", discountMinor);
        return new AnalyticsFact(
                "CouponRedeemed:" + couponInstanceId + ":" + checkoutId,
                Long.toString(couponInstanceId),
                "coupon-redeemed:" + couponInstanceId + ":" + checkoutId,
                "commerce/marketing", "CouponRedeemed", occurredAt, PRODUCER_CORE,
                Long.toString(couponInstanceId), VERSION, subjectId, payload,
                MARKETING_TOPIC, Long.toString(couponInstanceId));
    }

    public static AnalyticsFact couponReleased(long couponInstanceId, String subjectId,
            long checkoutId, long couponTemplateId, long shopId, String releasedStatus,
            Instant occurredAt) {
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("subject_id", subjectId);
        payload.put("actor_key", subjectId);
        payload.put("coupon_instance_id", Long.toString(couponInstanceId));
        payload.put("checkout_id", Long.toString(checkoutId));
        payload.put("coupon_template_id", Long.toString(couponTemplateId));
        payload.put("shop_id", Long.toString(shopId));
        payload.put("released_status", releasedStatus);
        return new AnalyticsFact(
                "CouponReleased:" + couponInstanceId + ":" + checkoutId,
                Long.toString(couponInstanceId),
                "coupon-released:" + couponInstanceId + ":" + checkoutId,
                "commerce/marketing", "CouponReleased", occurredAt, PRODUCER_CORE,
                Long.toString(couponInstanceId), VERSION, subjectId, payload,
                MARKETING_TOPIC, Long.toString(couponInstanceId));
    }

    public static AnalyticsFact reviewSubmitted(long reviewId, long merchantOrderId, int lineNo,
            String subjectId, long shopId, long productId, String eligibilityReference,
            Instant occurredAt) {
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("review_id", Long.toString(reviewId));
        payload.put("merchant_order_id", Long.toString(merchantOrderId));
        payload.put("lineNo", lineNo);
        payload.put("subject_id", subjectId);
        payload.put("shop_id", Long.toString(shopId));
        payload.put("product_id", Long.toString(productId));
        payload.put("eligibility_reference", eligibilityReference);
        return new AnalyticsFact(
                "ReviewSubmitted:" + reviewId,
                Long.toString(merchantOrderId),
                "review:" + reviewId,
                "commerce/review", "ReviewSubmitted", occurredAt, PRODUCER_CORE,
                Long.toString(reviewId), VERSION, subjectId, payload,
                REVIEW_TOPIC, Long.toString(reviewId));
    }

    public static AnalyticsFact reviewModerated(long reviewId, String decisionId, String status,
            long version, Instant occurredAt) {
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("review_id", Long.toString(reviewId));
        payload.put("decision_id", decisionId);
        payload.put("status", status);
        payload.put("version", version);
        return new AnalyticsFact(
                "ReviewModerated:" + reviewId + ":" + version,
                Long.toString(reviewId),
                "review:" + reviewId + ":status:" + version,
                "commerce/review", "ReviewModerated", occurredAt, PRODUCER_CORE,
                Long.toString(reviewId), Long.toString(version), null, payload,
                REVIEW_TOPIC, Long.toString(reviewId));
    }

    public static AnalyticsFact conversationDraftCreated(long conversationId, long shopId,
            String initiatorSubjectId, Instant occurredAt) {
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("conversation_id", Long.toString(conversationId));
        payload.put("shop_id", Long.toString(shopId));
        return new AnalyticsFact(
                "ConversationDraftCreated:" + conversationId,
                Long.toString(conversationId),
                "conversation:" + conversationId + ":draft",
                "commerce/messaging", "ConversationDraftCreated", occurredAt, PRODUCER_CORE,
                Long.toString(conversationId), "1", initiatorSubjectId, payload,
                MESSAGING_TOPIC, Long.toString(conversationId));
    }

    public static AnalyticsFact conversationInitiated(long conversationId, String buyerSubjectId,
            long shopId, long version, Instant occurredAt) {
        Map<String, Object> payload = new LinkedHashMap<>();
        payload.put("conversation_id", Long.toString(conversationId));
        payload.put("buyer_subject_id", buyerSubjectId);
        payload.put("shop_id", Long.toString(shopId));
        return new AnalyticsFact(
                "ConversationInitiated:" + conversationId,
                Long.toString(conversationId),
                "conversation:" + conversationId + ":initiated",
                "commerce/messaging", "ConversationInitiated", occurredAt, PRODUCER_CORE,
                Long.toString(conversationId), Long.toString(version), buyerSubjectId, payload,
                MESSAGING_TOPIC, Long.toString(conversationId));
    }
}
