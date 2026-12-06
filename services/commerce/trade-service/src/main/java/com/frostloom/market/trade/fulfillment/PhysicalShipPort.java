package com.frostloom.market.trade.fulfillment;

/** The carrier's shipment interface. */
public interface PhysicalShipPort {

    String ship(long orderId, long lineId, long quantity, FulfillmentRef ref);
}
