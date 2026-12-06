package com.frostloom.market.trade.fulfillment;

/**
 * The canonical reference for one fulfilled unit.
 *
 * <p>Trade, Billing and the audit trail must encode the same logical unit to the
 * same bytes: the reference is Billing's unique key, and it is what makes a
 * replay after an unknown outcome a no-op rather than a second grant.
 *
 * <p>Each kind has its own prefix on purpose. A shipment's reference is not a
 * credit's reference, so a mixed group can never collide across kinds, and the
 * unique key Billing enforces on {@code (ref_type, ref_id)} sees one stable
 * string per logical grant.
 */
public record FulfillmentRef(String kind, long orderId, long lineId) {

    /** The wire form: {@code <prefix>:<orderId>:<lineId>}. */
    public String encode() {
        return prefix(kind) + ":" + orderId + ":" + lineId;
    }

    private static String prefix(String kind) {
        return switch (kind) {
            case "AI_CREDIT" -> "mall-credit";
            case "SUBSCRIPTION" -> "mall-subscription";
            case "PHYSICAL" -> "mall-ship";
            default -> throw new IllegalArgumentException("unknown fulfilment kind: " + kind);
        };
    }
}
