package com.frostloom.market.review;

import java.util.Optional;

/**
 * Reads Trade's purchase facts. Cross-Schema joins are forbidden, so the
 * review side asks for one line and gets a value, never a query plan that
 * touches Trade's tables.
 */
public interface PurchasedLinePort {

    Optional<PurchasedLine> findLine(long orderId, long lineId);

    /** The buyer's newest delivered line for a product, for product-page reviews. */
    default Optional<PurchasedLine> findDeliveredLineForProduct(String subjectId, long productId) {
        return Optional.empty();
    }
}
