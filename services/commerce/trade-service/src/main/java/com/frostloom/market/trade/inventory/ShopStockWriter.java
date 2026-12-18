package com.frostloom.market.trade.inventory;

/** Narrow stock-in seam so the merchant endpoint can be tested without a database. */
public interface ShopStockWriter {

    void stockIn(long skuId, long quantity, String reason, String idemKey);
}
