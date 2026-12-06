package com.frostloom.market.trade.checkout;

import java.util.List;

/**
 * A buyer's cart, scoped by subject.
 *
 * <p>The write methods exist here, on the same port, because the version and
 * the line must move together: a line written without a version bump would let
 * a stale preview confirm a cart the buyer no longer has.
 */
public interface CartRepository {

    List<CartLine> linesFor(String subjectId);

    /** A monotonically increasing version; a changed cart must change it. */
    long versionFor(String subjectId);

    /** Adds quantity, merging into the buyer's existing line. Idempotent on the key. */
    void add(String subjectId, long skuId, long productId, long shopId, int quantity,
            String idemKey);

    /** Sets a line's quantity; zero removes it. */
    void setQuantity(String subjectId, long skuId, int quantity);

    void remove(String subjectId, long skuId);
}
