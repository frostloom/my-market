package com.frostloom.market.trade.payment;

/**
 * Runs a unit of work in one transaction.
 *
 * <p>Payment exists here because settlement, the checkout's state and the
 * fulfilment event must commit together. If any of them fails, none may remain:
 * a charge with no task ships nothing, and a task with no charge ships an order
 * nobody paid for.
 */
public interface TransactionRunner {

    void inTransaction(Runnable body);
}
