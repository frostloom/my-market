package com.frostloom.market.edge;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;

/**
 * Commerce edge: the customer-facing entry point.
 *
 * <p>No business API in this phase. The application exists so the module has a
 * real entry point, a health surface and a place for the security seam
 * ({@link PrincipalAuthenticationConverter}) to be wired.
 */
@SpringBootApplication
public class EdgeApplication {

    public static void main(String[] args) {
        SpringApplication.run(EdgeApplication.class, args);
    }
}
