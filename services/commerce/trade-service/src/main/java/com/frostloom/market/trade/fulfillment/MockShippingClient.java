package com.frostloom.market.trade.fulfillment;

import java.util.HashMap;
import java.util.Map;

/**
 * The first-release shipper.
 *
 * <p>There is no carrier integration yet, so this records the shipment and
 * returns a deterministic mock tracking number. It is a real adapter in one
 * sense that matters: the reference is the key, so asking to ship the same line
 * twice returns the same tracking number instead of creating a second
 * shipment. That is the property the executor's recovery depends on, and the
 * first real carrier client must preserve it.
 */
public final class MockShippingClient implements PhysicalShipPort {

    private final Map<String, String> trackingByRef = new HashMap<>();

    @Override
    public synchronized String ship(long orderId, long lineId, long quantity, FulfillmentRef ref) {
        return trackingByRef.computeIfAbsent(ref.encode(),
                key -> "MOCK-" + orderId + "-" + lineId + "-" + quantity);
    }

    /** How many distinct shipments this client has accepted; a test hook. */
    public synchronized int shipmentCount() {
        return trackingByRef.size();
    }
}
