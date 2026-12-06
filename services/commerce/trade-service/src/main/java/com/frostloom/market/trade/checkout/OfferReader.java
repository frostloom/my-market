package com.frostloom.market.trade.checkout;

import com.frostloom.market.catalog.SellableOfferSnapshot;
import java.util.Optional;

/** Reads the current sellable offer for a SKU, or empty when it is not sellable. */
public interface OfferReader {

    Optional<SellableOfferSnapshot> offerFor(long skuId);
}
