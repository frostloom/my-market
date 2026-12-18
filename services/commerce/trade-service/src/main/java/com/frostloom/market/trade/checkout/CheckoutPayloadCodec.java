package com.frostloom.market.trade.checkout;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.trade.order.ShippingAddress;
import java.time.Instant;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/**
 * The stored form of a preview.
 *
 * <p>A preview is a snapshot of what the buyer was shown, so it is stored whole
 * rather than re-derived: confirm compares the live offers against this, and a
 * re-derivation would compare the live offers against themselves. The JSON is
 * written by this codec and read only by it, so its shape is private; the
 * columns beside it are what a query can filter on.
 */
final class CheckoutPayloadCodec {

    /**
     * The JSON mapper is built here, not injected: the trade module does not
     * otherwise depend on Spring's Jackson auto-configuration, and a codec that
     * only ever reads what it wrote must not inherit whatever global
     * configuration a later bean happens to add.
     */
    private static final ObjectMapper JSON = new ObjectMapper();

    String encodePreview(PreviewSnapshot snapshot) {
        ObjectNode root = JSON.createObjectNode();
        root.put("subjectId", snapshot.subjectId());
        root.put("cartVersion", snapshot.cartVersion());
        root.put("hash", snapshot.hash());
        root.put("quoteVersion", snapshot.quoteVersion());
        root.put("expiresAt", snapshot.expiresAt().toString());
        root.put("discountCents", snapshot.discountCents());
        ArrayNode couponIds = root.putArray("couponIds");
        snapshot.couponIds().forEach(couponIds::add);
        ObjectNode shipping = root.putObject("shipping");
        shipping.put("method", snapshot.shipping().method());
        shipping.put("feeCents", snapshot.shipping().feeCents());
        ObjectNode planRefs = root.putObject("planRefs");
        snapshot.planRefs().forEach((skuId, planRef) -> {
            if (planRef == null) {
                planRefs.putNull(String.valueOf(skuId));
            } else {
                planRefs.put(String.valueOf(skuId), planRef);
            }
        });
        ArrayNode lines = root.putArray("lines");
        for (PreviewLine line : snapshot.lines()) {
            ObjectNode node = lines.addObject();
            node.put("lineId", line.lineId());
            node.put("skuId", line.skuId());
            node.put("productId", line.productId());
            node.put("shopId", line.shopId());
            node.put("quantity", line.quantity());
            node.put("unitPriceCents", line.unitPriceCents());
            node.put("allocatedCents", line.allocatedCents());
            node.put("entitlementPlanRef", line.entitlementPlanRef());
            node.put("entitlementKind", line.entitlementKind().name());
            node.put("beneficiaryWorkspaceId", line.beneficiaryWorkspaceId());
        }
        if (snapshot.shippingAddress() != null) {
            ObjectNode address = root.putObject("shippingAddress");
            ShippingAddress a = snapshot.shippingAddress();
            address.put("addressId", a.addressId());
            address.put("recipient", a.recipient());
            address.put("phone", a.phone());
            address.put("province", a.province());
            address.put("city", a.city());
            address.put("district", a.district());
            address.put("detail", a.detail());
            address.put("label", a.label());
        }
        ArrayNode orders = root.putArray("merchantOrders");
        for (PreviewMerchantOrder order : snapshot.merchantOrders()) {
            ObjectNode node = orders.addObject();
            node.put("shopId", order.shopId());
            node.put("payableCents", order.payableCents());
            ArrayNode lineIds = node.putArray("lineIds");
            order.lineIds().forEach(lineIds::add);
        }
        return root.toString();
    }

    PreviewSnapshot decodePreview(String payload) {
        try {
            JsonNode root = JSON.readTree(payload);
            Map<Long, String> planRefs = new LinkedHashMap<>();
            root.get("planRefs").properties().forEach(entry ->
                    planRefs.put(Long.valueOf(entry.getKey()),
                            entry.getValue().isNull() ? null : entry.getValue().asText()));
            List<PreviewLine> lines = new ArrayList<>();
            for (JsonNode node : root.get("lines")) {
                lines.add(new PreviewLine(node.get("lineId").asLong(), node.get("skuId").asLong(),
                        node.get("productId").asLong(), node.get("shopId").asLong(),
                        node.get("quantity").asLong(), node.get("unitPriceCents").asLong(),
                        node.get("allocatedCents").asLong(),
                        node.get("entitlementPlanRef").isNull() ? null
                                : node.get("entitlementPlanRef").asText(),
                        EntitlementKind.valueOf(node.get("entitlementKind").asText()),
                        node.get("beneficiaryWorkspaceId").asLong()));
            }
            List<PreviewMerchantOrder> orders = new ArrayList<>();
            for (JsonNode node : root.get("merchantOrders")) {
                List<Long> lineIds = new ArrayList<>();
                node.get("lineIds").forEach(id -> lineIds.add(id.asLong()));
                orders.add(new PreviewMerchantOrder(node.get("shopId").asLong(),
                        node.get("payableCents").asLong(), lineIds));
            }
            JsonNode shipping = root.get("shipping");
            // A preview stored before coupons existed has neither key; reading
            // it as "no coupons, no discount" is what it meant.
            long discount = root.has("discountCents") ? root.get("discountCents").asLong() : 0L;
            List<Long> couponIds = new ArrayList<>();
            if (root.has("couponIds")) {
                root.get("couponIds").forEach(id -> couponIds.add(id.asLong()));
            }
            ShippingAddress address = null;
            if (root.has("shippingAddress") && !root.get("shippingAddress").isNull()) {
                JsonNode a = root.get("shippingAddress");
                address = new ShippingAddress(a.get("addressId").asLong(),
                        a.get("recipient").asText(), a.get("phone").asText(),
                        a.get("province").asText(), a.get("city").asText(),
                        a.get("district").asText(), a.get("detail").asText(),
                        a.get("label").asText());
            }
            return new PreviewSnapshot(root.get("subjectId").asText(),
                    root.get("cartVersion").asLong(), root.get("hash").asText(),
                    root.get("quoteVersion").asLong(),
                    new ShippingSelection(shipping.get("method").asText(),
                            shipping.get("feeCents").asLong()),
                    Instant.parse(root.get("expiresAt").asText()), planRefs, lines, orders,
                    discount, couponIds, address);
        } catch (JsonProcessingException broken) {
            throw new IllegalStateException("the stored preview is not readable", broken);
        }
    }
}
