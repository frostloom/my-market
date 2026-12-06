package com.frostloom.market.trade.checkout;

/**
 * Reserves stock for a checkout line.
 *
 * <p>The buyer is part of the key: a reservation is scoped by who made it, so
 * two buyers who happen to send the same operation id do not share one hold.
 * Throws if stock is short.
 */
public interface InventoryPort {

    long reserve(String buyerSubjectId, long skuId, long quantity, String idemKey);

    void release(long reservationId);
}
