package com.frostloom.market.trade.order;

import java.util.List;
import java.util.Optional;

/** Reads orders for the buyer who placed them. */
public interface OrderReader {

    /** The order, or empty when it does not exist. Ownership is the caller's check. */
    Optional<OrderView> find(long checkoutId);

    /** The buyer's orders, newest first. */
    List<OrderView> listFor(String subjectId);
}
