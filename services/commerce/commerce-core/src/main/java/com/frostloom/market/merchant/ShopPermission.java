package com.frostloom.market.merchant;

/** What an actor wants to do inside a shop. */
public enum ShopPermission {
    MANAGE_SHOP,
    MANAGE_PRODUCTS,
    VIEW_ORDERS,
    /**
     * Decide and execute an order's after-sale, which moves money back to the
     * buyer.
     *
     * <p>Deliberately separate from {@link #VIEW_ORDERS}: reading a shop's
     * orders is routine staff work, while approving a refund is the owner's.
     * Staff holds the first and not the second.
     */
    MANAGE_ORDERS
}
