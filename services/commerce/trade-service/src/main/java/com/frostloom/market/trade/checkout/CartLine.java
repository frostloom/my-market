package com.frostloom.market.trade.checkout;

/** One line in a buyer's cart. */
public record CartLine(long skuId, long productId, long shopId, long quantity) {

    public CartLine {
        if (quantity <= 0) {
            throw new IllegalArgumentException("cart line quantity must be positive");
        }
    }
}
