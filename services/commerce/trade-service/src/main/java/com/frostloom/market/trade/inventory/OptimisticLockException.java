package com.frostloom.market.trade.inventory;

/**
 * The row changed between the caller reading it and writing it.
 *
 * <p>Declared here rather than shared with the merchant package: trade-service
 * depends on commerce-core, not the other way round, and an inventory conflict
 * is a trade concern with its own meaning — a reservation or ledger version,
 * not an application review version.
 */
public class OptimisticLockException extends RuntimeException {

    private static final long serialVersionUID = 1L;

    public OptimisticLockException(String message) {
        super(message);
    }
}
