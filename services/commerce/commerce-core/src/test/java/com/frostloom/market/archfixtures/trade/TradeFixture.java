package com.frostloom.market.archfixtures.trade;

import com.frostloom.market.archfixtures.core.CoreFixture;

/**
 * The allowed direction: trade may depend on core. It is the positive control
 * for the core→trade rule — this class must never be reported.
 */
public final class TradeFixture {

    private final CoreFixture core = new CoreFixture();

    public String name() {
        return "trade-of-" + core.name();
    }
}
