package com.frostloom.market.core;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;

/**
 * Commerce core: the authoritative domain for accounts, merchants, catalog,
 * pricing, marketing, review and messaging.
 *
 * <p>No business API in this phase. The application exists so the module has a
 * real entry point, a health surface and a place to hang the ArchUnit boundary
 * that keeps trade from leaking in and mappers out of controllers.
 */
@SpringBootApplication
public class CoreApplication {

    public static void main(String[] args) {
        SpringApplication.run(CoreApplication.class, args);
    }
}
