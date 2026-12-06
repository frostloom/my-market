package com.frostloom.market.edge;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;
import org.springframework.boot.autoconfigure.jdbc.DataSourceAutoConfiguration;

/**
 * Commerce edge: the customer-facing entry point.
 *
 * <p>No business API in this phase beyond onboarding. The application exists so
 * the module has a real entry point, a health surface and a place for the
 * security seam ({@link PrincipalAuthenticationConverter}) to be wired.
 *
 * <p>{@link DataSourceAutoConfiguration} is excluded on purpose. The edge
 * service must boot with no database so its health surface can report the
 * missing configuration; Boot's auto-configuration refuses to start instead,
 * which turns "database not configured" into "container crash-loops". The
 * datasource is created explicitly, only when a URL is present.
 */
@SpringBootApplication(exclude = DataSourceAutoConfiguration.class)
public class EdgeApplication {

    public static void main(String[] args) {
        SpringApplication.run(EdgeApplication.class, args);
    }
}
