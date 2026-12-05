package com.frostloom.market.trade;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;

/**
 * Trade service: cart, inventory, checkout, order, payment, fulfilment,
 * aftersale and reconciliation — the single writer for stock and orders.
 *
 * <p>No business API in this phase.
 */
@SpringBootApplication
public class TradeApplication {

    public static void main(String[] args) {
        SpringApplication.run(TradeApplication.class, args);
    }
}
