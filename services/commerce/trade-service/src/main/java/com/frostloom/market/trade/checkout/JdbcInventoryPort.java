package com.frostloom.market.trade.checkout;

import com.frostloom.market.trade.inventory.InventoryLedgerService;
import com.frostloom.market.trade.inventory.OwnerType;

/**
 * Reserves checkout stock through the authoritative ledger.
 *
 * <p>The reservation's owner is the buyer, so its idempotency key is scoped by
 * subject: two buyers who send the same operation id hold two units, and one
 * buyer's retry holds one. The key is the caller's, never derived from a
 * timestamp or a random value — a retry must land on the same row.
 *
 * <p>A release is a best-effort compensation for a confirm that failed after
 * reserving. It is not allowed to mask the original failure: the reservation
 * it names is the one this port made, so the version read is the one the
 * ledger assigned.
 */
public final class JdbcInventoryPort implements InventoryPort {

    private final InventoryLedgerService ledger;

    public JdbcInventoryPort(InventoryLedgerService ledger) {
        this.ledger = ledger;
    }

    @Override
    public long reserve(String buyerSubjectId, long skuId, long quantity, String idemKey) {
        return ledger.reserve(skuId, quantity, OwnerType.CUSTOMER, 0L,
                buyerSubjectId + ":" + idemKey);
    }

    @Override
    public void release(long reservationId) {
        ledger.release(reservationId, ledger.reservationVersion(reservationId), "CHECKOUT_FAILED");
    }

    @Override
    public void commit(long reservationId) {
        ledger.commit(reservationId, ledger.reservationVersion(reservationId));
    }
}
