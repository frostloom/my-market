package com.frostloom.market.trade.fulfillment;

/** The carrier explicitly refused the shipment before taking the parcel. */
public final class ShipmentRefusedException extends ShipmentUnavailableException {

    private static final long serialVersionUID = 1L;

    public ShipmentRefusedException(String message) {
        super(message);
    }
}
