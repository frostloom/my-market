package com.frostloom.market.analytics;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.time.Instant;
import java.util.List;
import java.util.Set;
import org.junit.jupiter.api.Test;

/** Contract tests for the shared envelope and the catalogue fact builders. */
class AnalyticsEnvelopeTest {

    private static final ObjectMapper JSON = new ObjectMapper();
    private static final Instant AT = Instant.parse("2026-12-15T10:00:00Z");

    @Test
    void checkoutConfirmedMatchesTheSharedEnvelopeShape() throws Exception {
        AnalyticsFact fact = CommerceFacts.checkoutConfirmed(501L, 901L, "buyer-1", 7L, 3L,
                Instant.parse("2026-12-15T10:15:00Z"),
                List.of(new CommerceFacts.CheckoutLine(1, 42L, 2, 3800L, 77L)), AT);

        JsonNode envelope = JSON.readTree(AnalyticsEnvelopeCodec.encode(fact));

        assertEquals(Set.of("event_id", "business_id", "idempotency_key", "domain_owner", "kind",
                "type", "version", "occurred_at", "producer", "aggregate_id",
                "aggregate_version", "context", "payload"), fieldNames(envelope));
        assertEquals("fact", envelope.get("kind").asText());
        assertEquals("v1", envelope.get("version").asText());
        assertEquals("commerce/trade", envelope.get("domain_owner").asText());
        assertEquals("CheckoutConfirmed", envelope.get("type").asText());
        assertEquals("2026-12-15T10:00:00Z", envelope.get("occurred_at").asText());
        assertEquals("buyer-1", envelope.get("context").get("subject_id").asText());

        JsonNode payload = envelope.get("payload");
        assertEquals("501", payload.get("checkout_id").asText());
        assertEquals("901", payload.get("merchant_order_id").asText());
        assertEquals("buyer-1", payload.get("buyer_subject_id").asText());
        assertEquals("7", payload.get("shop_id").asText());
        assertEquals("3", payload.get("merchant_id").asText());
        assertEquals("2026-12-15T10:15:00Z", payload.get("payment_deadline").asText());
        assertEquals(2, payload.get("paid_quantity").asInt());
        JsonNode line = payload.get("lines").get(0);
        assertEquals(1, line.get("line_no").asInt());
        assertEquals("42", line.get("product_id").asText());
        assertEquals(2, line.get("quantity").asInt());
        assertEquals(3800, line.get("paid_amount_rmb_minor").asLong());
        assertEquals("77", line.get("fulfillment_group_id").asText());
        assertEquals("commerce.trade.facts.v1", fact.topic());
        assertEquals("501", fact.partitionKey());
    }

    @Test
    void paymentSucceededUsesCheckoutAsBusinessJoinAnchor() throws Exception {
        AnalyticsFact fact = CommerceFacts.paymentSucceeded(501L, 44L, "buyer-1", 3800L, "RMB",
                true, AT);
        JsonNode envelope = JSON.readTree(AnalyticsEnvelopeCodec.encode(fact));
        JsonNode payload = envelope.get("payload");

        assertEquals("501", envelope.get("business_id").asText());
        assertEquals("501", payload.get("checkout_id").asText());
        assertEquals("44", payload.get("payment_attempt_id").asText());
        assertEquals("buyer-1", payload.get("buyer_subject_id").asText());
        assertEquals(3800, payload.get("paid_amount_rmb_minor").asLong());
        assertEquals("RMB", payload.get("currency").asText());
        assertTrue(payload.get("valid_checkout_payment").asBoolean());
        assertEquals("PaymentSucceeded", envelope.get("type").asText());
    }

    @Test
    void refundSucceededCarriesLineGrainAndMerchandiseKind() throws Exception {
        AnalyticsFact fact = CommerceFacts.refundSucceeded(88L, 901L, 2, 501L, "buyer-1", 7L,
                42L, 1, 1900L, "paid-line-merchandise", AT);
        JsonNode payload = JSON.readTree(AnalyticsEnvelopeCodec.encode(fact)).get("payload");
        assertEquals("88", payload.get("refund_id").asText());
        assertEquals("901", payload.get("merchant_order_id").asText());
        assertEquals(2, payload.get("lineNo").asInt());
        assertEquals("501", payload.get("checkout_id").asText());
        assertEquals("buyer-1", payload.get("buyer_subject_id").asText());
        assertEquals("7", payload.get("shop_id").asText());
        assertEquals("42", payload.get("product_id").asText());
        assertEquals(1, payload.get("refunded_quantity").asInt());
        assertEquals(1900, payload.get("refund_rmb_minor").asLong());
        assertEquals("paid-line-merchandise", payload.get("refund_kind").asText());
    }

    @Test
    void fulfillmentCompletedCarriesDeliveredLinesAndMerchantOrderAnchor() throws Exception {
        AnalyticsFact fact = CommerceFacts.fulfillmentCompleted(77L, 501L, 901L, "buyer-1", 7L,
                3L, "PHYSICAL",
                List.of(new CommerceFacts.DeliveredLine(1, 42L, 2, true),
                        new CommerceFacts.DeliveredLine(2, 43L, 1, false)), AT);
        JsonNode envelope = JSON.readTree(AnalyticsEnvelopeCodec.encode(fact));
        JsonNode payload = envelope.get("payload");

        assertEquals("commerce.trade.facts.v1", fact.topic());
        assertEquals("501", fact.partitionKey());
        assertEquals("901", envelope.get("business_id").asText());
        assertEquals("FulfillmentCompleted", envelope.get("type").asText());
        assertEquals("77", payload.get("fulfillment_group_id").asText());
        assertEquals("901", payload.get("merchant_order_id").asText());
        assertEquals("buyer-1", payload.get("buyer_subject_id").asText());
        assertEquals("7", payload.get("shop_id").asText());
        assertEquals("3", payload.get("merchant_id").asText());
        assertEquals("PHYSICAL", payload.get("fulfillment_kind").asText());
        JsonNode line = payload.get("delivered_lines").get(0);
        assertEquals(1, line.get("line_no").asInt());
        assertEquals("42", line.get("product_id").asText());
        assertEquals(2, line.get("quantity").asInt());
        assertTrue(line.get("review_eligible").asBoolean());
        assertFalse(payload.get("delivered_lines").get(1).get("review_eligible").asBoolean());
    }

    @Test
    void marketingFactsGoToTheMarketingTopicWithCouponPartitionKey() {
        AnalyticsFact claimed = CommerceFacts.couponClaimed(12L, "buyer-1", 5L, 0L, AT);
        AnalyticsFact redeemed = CommerceFacts.couponRedeemed(12L, "buyer-1", 501L, 5L, 0L,
                500L, AT);

        assertEquals("commerce.marketing.facts.v1", claimed.topic());
        assertEquals("commerce/marketing", claimed.domainOwner());
        assertEquals("12", claimed.partitionKey());
        assertEquals("commerce.marketing.facts.v1", redeemed.topic());
        assertEquals("12", redeemed.partitionKey());
        assertEquals(500L, redeemed.payload().get("discount_rmb_minor"));
    }

    @Test
    void reviewSubmittedCarriesEligibilityAndNeverReviewText() throws Exception {
        AnalyticsFact fact = CommerceFacts.reviewSubmitted(70L, 901L, 2, "buyer-1", 7L, 42L,
                "delivered-line:501:22", AT);
        String encoded = AnalyticsEnvelopeCodec.encode(fact);
        JsonNode payload = JSON.readTree(encoded).get("payload");

        assertEquals("commerce.review.facts.v1", fact.topic());
        assertEquals("70", fact.partitionKey());
        assertEquals("901", JSON.readTree(encoded).get("business_id").asText());
        assertEquals("70", payload.get("review_id").asText());
        assertEquals("901", payload.get("merchant_order_id").asText());
        assertEquals(2, payload.get("lineNo").asInt());
        assertEquals("buyer-1", payload.get("subject_id").asText());
        assertEquals("7", payload.get("shop_id").asText());
        assertEquals("42", payload.get("product_id").asText());
        assertEquals("delivered-line:501:22", payload.get("eligibility_reference").asText());
        assertFalse(payload.has("text"));
        assertFalse(encoded.contains("secret review text"));
    }

    @Test
    void couponReleasedAndReviewModeratedMatchTheCatalogPayloads() throws Exception {
        AnalyticsFact released = CommerceFacts.couponReleased(12L, "buyer-1", 501L, 5L, 0L,
                "EXPIRED", AT);
        assertEquals("commerce.marketing.facts.v1", released.topic());
        assertEquals("12", released.partitionKey());
        JsonNode releasedEnvelope = JSON.readTree(AnalyticsEnvelopeCodec.encode(released));
        assertEquals("CouponReleased", releasedEnvelope.get("type").asText());
        assertEquals("commerce/marketing", releasedEnvelope.get("domain_owner").asText());
        assertEquals("CouponReleased:12:501", releasedEnvelope.get("event_id").asText());
        assertEquals("coupon-released:12:501",
                releasedEnvelope.get("idempotency_key").asText());
        assertEquals("buyer-1", releasedEnvelope.get("context").get("subject_id").asText());
        JsonNode releasedPayload = releasedEnvelope.get("payload");
        assertEquals("buyer-1", releasedPayload.get("subject_id").asText());
        assertEquals("buyer-1", releasedPayload.get("actor_key").asText());
        assertEquals("12", releasedPayload.get("coupon_instance_id").asText());
        assertEquals("501", releasedPayload.get("checkout_id").asText());
        assertEquals("5", releasedPayload.get("coupon_template_id").asText());
        assertEquals("0", releasedPayload.get("shop_id").asText());
        assertEquals("EXPIRED", releasedPayload.get("released_status").asText());

        AnalyticsFact moderated = CommerceFacts.reviewModerated(70L, "review:70:status:2",
                "PUBLISHED", 2L, AT);
        assertEquals("commerce.review.facts.v1", moderated.topic());
        assertEquals("70", moderated.partitionKey());
        String moderatedJson = AnalyticsEnvelopeCodec.encode(moderated);
        JsonNode moderatedEnvelope = JSON.readTree(moderatedJson);
        assertEquals("ReviewModerated", moderatedEnvelope.get("type").asText());
        assertEquals("commerce/review", moderatedEnvelope.get("domain_owner").asText());
        assertEquals("ReviewModerated:70:2", moderatedEnvelope.get("event_id").asText());
        assertEquals("review:70:status:2", moderatedEnvelope.get("idempotency_key").asText());
        assertEquals("2", moderatedEnvelope.get("aggregate_version").asText());
        assertFalse(moderatedEnvelope.has("context"));
        JsonNode moderatedPayload = moderatedEnvelope.get("payload");
        assertEquals("70", moderatedPayload.get("review_id").asText());
        assertEquals("review:70:status:2", moderatedPayload.get("decision_id").asText());
        assertEquals("PUBLISHED", moderatedPayload.get("status").asText());
        assertEquals(2L, moderatedPayload.get("version").asLong());
        assertFalse(moderatedPayload.has("text"));
        assertFalse(moderatedJson.contains("review text"));
    }

    @Test
    void messagingFactsCarryOnlyConversationMetadataOnFactsTopic() throws Exception {
        AnalyticsFact draft = CommerceFacts.conversationDraftCreated(9001L, 8L, "buyer-1", AT);
        AnalyticsFact initiated = CommerceFacts.conversationInitiated(9001L, "buyer-1", 8L, 2L, AT);

        assertEquals("commerce.messaging.facts.v1", draft.topic());
        assertEquals("9001", draft.partitionKey());
        assertEquals("9001", initiated.partitionKey());

        JsonNode draftEnvelope = JSON.readTree(AnalyticsEnvelopeCodec.encode(draft));
        assertEquals("commerce/messaging", draftEnvelope.get("domain_owner").asText());
        assertEquals("ConversationDraftCreated", draftEnvelope.get("type").asText());
        assertEquals("conversation:9001:draft", draftEnvelope.get("idempotency_key").asText());
        assertEquals("1", draftEnvelope.get("aggregate_version").asText());
        assertEquals("buyer-1", draftEnvelope.get("context").get("subject_id").asText());
        JsonNode draftPayload = draftEnvelope.get("payload");
        assertEquals("9001", draftPayload.get("conversation_id").asText());
        assertEquals("8", draftPayload.get("shop_id").asText());
        assertFalse(draftPayload.has("body"));
        assertFalse(draftPayload.has("participants"));

        JsonNode initiatedEnvelope = JSON.readTree(AnalyticsEnvelopeCodec.encode(initiated));
        assertEquals("ConversationInitiated", initiatedEnvelope.get("type").asText());
        assertEquals("conversation:9001:initiated",
                initiatedEnvelope.get("idempotency_key").asText());
        assertEquals("2", initiatedEnvelope.get("aggregate_version").asText());
        assertEquals("buyer-1", initiatedEnvelope.get("context").get("subject_id").asText());
        JsonNode initiatedPayload = initiatedEnvelope.get("payload");
        assertEquals("9001", initiatedPayload.get("conversation_id").asText());
        assertEquals("buyer-1", initiatedPayload.get("buyer_subject_id").asText());
        assertEquals("8", initiatedPayload.get("shop_id").asText());
        assertFalse(initiatedPayload.has("body"));
        assertFalse(initiatedPayload.has("participants"));
    }

    private static Set<String> fieldNames(JsonNode node) {
        java.util.Set<String> names = new java.util.HashSet<>();
        node.fieldNames().forEachRemaining(names::add);
        return names;
    }
}
