package com.frostloom.market.messaging;

import java.util.Optional;

/**
 * The facts a conversation's context is checked against.
 *
 * <p>A conversation claims to be about an order, a product or an after-sale
 * case. That claim is not the permission: the initiator must be the order's
 * buyer, and the shop must be the order's (or the product's) shop. The facts
 * live in Trade and Catalog, so this port asks for a value rather than joining
 * across schemas.
 */
public interface ConversationContextPort {

    /** The order's buyer and shop, or empty when no such order exists. */
    Optional<OrderContext> order(long orderId);

    /** The shop that sells a product, or empty when no such product exists. */
    Optional<Long> shopOfProduct(long productId);

    /** The after-sale case's buyer and shop, or empty when no such case exists. */
    Optional<OrderContext> afterSale(long afterSaleId);

    record OrderContext(String buyerSubjectId, long shopId) {
    }
}
