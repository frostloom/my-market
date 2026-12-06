package com.frostloom.market.core;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;
import org.springframework.boot.autoconfigure.jdbc.DataSourceAutoConfiguration;

/**
 * Commerce core: the authoritative domain for accounts, merchants, catalog,
 * pricing, marketing, review and messaging.
 *
 * <p>No business API in this phase. The application exists so the module has a
 * real entry point, a health surface and a place to hang the ArchUnit boundary
 * that keeps trade from leaking in and mappers out of controllers.
 *
 * <p>{@link DataSourceAutoConfiguration} is excluded: core's domain classes
 * hold no SQL yet, and Boot's auto-configuration refuses to start without a
 * datasource, which would turn a missing database into a crash-looping pod that
 * never answers readiness. The health-starter's readiness check names the
 * missing key instead.
 */
@SpringBootApplication(exclude = DataSourceAutoConfiguration.class)
public class CoreApplication {

    public static void main(String[] args) {
        SpringApplication.run(CoreApplication.class, args);
    }
}
