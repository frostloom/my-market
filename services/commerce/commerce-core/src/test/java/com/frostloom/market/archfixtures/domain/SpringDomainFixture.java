package com.frostloom.market.archfixtures.domain;

import org.springframework.stereotype.Component;

/**
 * The violation the domain rule must catch: a class in a {@code ..domain..}
 * package importing a framework annotation.
 */
@Component
public final class SpringDomainFixture {

    public String name() {
        return "domain";
    }
}
