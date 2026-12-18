package com.frostloom.market.trade.checkout;

import com.frostloom.market.trade.order.ShippingAddress;
import java.util.Optional;

/** Reads a buyer's address from the Commerce Core address book by id. */
public interface ShippingAddressReader {

    Optional<ShippingAddress> find(String subjectId, long addressId);

    /** Used by deployments/tests that do not wire an address book. */
    static ShippingAddressReader none() {
        return (subjectId, addressId) -> Optional.empty();
    }
}
