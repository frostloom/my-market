package com.frostloom.market.catalog;

import java.util.Collection;
import java.util.Map;
import java.util.Optional;

/**
 * Read-only product labels exposed by the catalog authority.
 *
 * <p>Trade reads a product's name as a label on order and after-sale views
 * without joining the catalog table. The catalog keeps the write and owns the
 * query; callers supply the product ids their own snapshots reference.
 */
public interface ProductNameReader {

    /** One product's current name, or empty when the product no longer exists. */
    Optional<String> nameOf(long productId);

    /** Current names keyed by product id; unknown ids are absent from the map. */
    Map<Long, String> namesOf(Collection<Long> productIds);
}
