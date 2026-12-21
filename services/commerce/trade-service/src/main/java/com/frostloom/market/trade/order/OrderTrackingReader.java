package com.frostloom.market.trade.order;

import java.util.Optional;

/** Reads one order's logistics trajectory from the stored fulfilment facts. */
public interface OrderTrackingReader {

    Optional<OrderTrackingView> read(long checkoutId);
}
