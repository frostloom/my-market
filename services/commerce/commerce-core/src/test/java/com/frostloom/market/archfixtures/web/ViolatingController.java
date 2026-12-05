package com.frostloom.market.archfixtures.web;

import com.frostloom.market.archfixtures.mapper.ViolatingMapper;

/**
 * The violation the controller→mapper rule must catch: a controller-shaped
 * class holding a mapper.
 */
public final class ViolatingController {

    private final ViolatingMapper mapper = new ViolatingMapper();

    public String handle() {
        return mapper.sql();
    }
}
