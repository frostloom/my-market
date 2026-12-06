package com.frostloom.market.trade.checkout;

/**
 * A buyer's cart commands.
 *
 * <p>The buyer is the verified subject, never a request field. The cart's
 * version is what a checkout preview binds to, so every command that changes a
 * line moves it: a preview taken at version N must not confirm a cart that has
 * since changed.
 *
 * <p>{@code idemKey} is the client's command token. A retried add carries the
 * same key and is applied once; a genuinely second add carries a new key and
 * sums the quantity, which is what clicking "add" twice on one goods means.
 */
public final class CartService {

    private final CartRepository carts;

    public CartService(CartRepository carts) {
        this.carts = carts;
    }

    /** Adds quantity of one SKU, merging into the buyer's existing line. */
    public void add(String subjectId, long skuId, long productId, long shopId, int quantity,
            String idemKey) {
        requireSubject(subjectId);
        requirePositive(quantity);
        requireKey(idemKey);
        carts.add(subjectId, skuId, productId, shopId, quantity, idemKey);
    }

    /** Sets a line's quantity; zero removes it. */
    public void setQuantity(String subjectId, long skuId, int quantity) {
        requireSubject(subjectId);
        if (quantity < 0) {
            throw new IllegalArgumentException("cart quantity must not be negative, was " + quantity);
        }
        carts.setQuantity(subjectId, skuId, quantity);
    }

    /** Removes a line; removing a line that is not there is a no-op. */
    public void remove(String subjectId, long skuId) {
        requireSubject(subjectId);
        carts.remove(subjectId, skuId);
    }

    private static void requireSubject(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("a cart needs a buyer");
        }
    }

    private static void requirePositive(int quantity) {
        if (quantity <= 0) {
            throw new IllegalArgumentException("cart quantity must be positive, was " + quantity);
        }
    }

    private static void requireKey(String idemKey) {
        if (idemKey == null || idemKey.isBlank()) {
            throw new IllegalArgumentException("a cart command needs an idempotency key");
        }
    }
}
