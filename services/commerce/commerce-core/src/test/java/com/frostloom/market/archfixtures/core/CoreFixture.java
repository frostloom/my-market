package com.frostloom.market.archfixtures.core;

/**
 * A fixture that lives in a package matching {@code ..core..}.
 *
 * <p>It exists only so the architecture rule can be shown to fail when a core
 * class depends on trade. Production code never sees this package.
 */
public final class CoreFixture {

    public String name() {
        return "core";
    }
}
