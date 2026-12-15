package com.frostloom.market.trade.aftersale;

/** Runs the terminal refund writes in one transaction. */
@FunctionalInterface
public interface RefundTransactions {

    void inTransaction(Runnable body);

    static RefundTransactions direct() {
        return Runnable::run;
    }
}
