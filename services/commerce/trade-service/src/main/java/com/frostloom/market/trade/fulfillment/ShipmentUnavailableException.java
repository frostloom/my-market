package com.frostloom.market.trade.fulfillment;

/**
 * No carrier is configured, so the parcel was never handed over.
 *
 * <p>This is deliberately distinct from an unknown outcome. The shipment
 * certainly did not happen, so the unit must stay where it was and be retried
 * once a carrier exists — it must not be marked SHIPPED, and it must not be
 * put on the unknown-outcome backoff as if a parcel might be in transit.
 */
public class ShipmentUnavailableException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public ShipmentUnavailableException(String message) {
        super(message);
    }
}
