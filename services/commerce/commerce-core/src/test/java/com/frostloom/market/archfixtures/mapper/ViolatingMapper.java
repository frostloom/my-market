package com.frostloom.market.archfixtures.mapper;

/**
 * A class whose name ends in {@code Mapper}, so the controller rule treats it
 * as a persistence mapper. It has no behaviour; it only has to exist.
 */
public final class ViolatingMapper {

    public String sql() {
        return "select 1";
    }
}
