package com.frostloom.market.trade.fulfillment;

/** The carrier's shipment interface. */
public interface PhysicalShipPort {

    /**
     * Hands the parcel to the carrier and returns its tracking reference.
     *
     * <p>The reference is part of the contract, not a nicety: a shipment with
     * no reference cannot be traced, so a carrier that accepts the parcel but
     * returns none leaves the outcome unknown rather than shipped.
     */
    String ship(long orderId, long lineId, long quantity, FulfillmentRef ref);

    /** Whether a real carrier is wired to accept physical shipments. */
    default boolean configured() {
        return true;
    }

    /**
     * The port for a deployment with no carrier integration.
     *
     * <p>It refuses rather than pretending. A mock shipper in production would
     * mint a fake waybill and mark the order shipped, which is worse than an
     * order that visibly waits for a carrier.
     */
    static PhysicalShipPort unconfigured() {
        return new PhysicalShipPort() {
            @Override
            public String ship(long orderId, long lineId, long quantity, FulfillmentRef ref) {
                throw new ShipmentUnavailableException(
                        "no carrier is configured; shipment " + ref.encode() + " was not submitted");
            }

            @Override
            public boolean configured() {
                return false;
            }
        };
    }
}
