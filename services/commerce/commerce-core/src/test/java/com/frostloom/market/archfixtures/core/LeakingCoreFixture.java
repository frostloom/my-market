package com.frostloom.market.archfixtures.core;

import com.frostloom.market.archfixtures.trade.TradeFixture;

/**
 * The violation the core→trade rule must catch: a class in a {@code ..core..}
 * package holding a reference to a {@code ..trade..} class.
 */
public final class LeakingCoreFixture {

    private final TradeFixture trade = new TradeFixture();

    public String describe() {
        return trade.name();
    }
}
