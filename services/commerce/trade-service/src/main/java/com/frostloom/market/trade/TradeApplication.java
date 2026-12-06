package com.frostloom.market.trade;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;
import org.springframework.boot.autoconfigure.jdbc.DataSourceAutoConfiguration;

/**
 * Trade service: cart, inventory, checkout, order, payment, fulfilment,
 * aftersale and reconciliation — the single writer for stock and orders.
 *
 * <p>No business API in this phase beyond the inventory ledger.
 *
 * <p>{@link DataSourceAutoConfiguration} is excluded for the same reason as in
 * the edge service: Boot's auto-configuration refuses to start without a
 * datasource, which turns a missing database into a crash-looping pod that never
 * answers its readiness probe. The ledger creates its own datasource when a URL
 * is configured, and readiness reports DOWN when none is.
 */
@SpringBootApplication(exclude = DataSourceAutoConfiguration.class)
public class TradeApplication {

    public static void main(String[] args) {
        SpringApplication.run(TradeApplication.class, args);
    }
}
