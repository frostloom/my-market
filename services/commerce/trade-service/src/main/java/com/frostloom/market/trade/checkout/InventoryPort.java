package com.frostloom.market.trade.checkout;

/** Reserve stock for a checkout line. Throws if stock is short. */
public interface InventoryPort {

    long reserve(long skuId, long quantity, String idemKey);

    void release(long reservationId);
}
