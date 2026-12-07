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
 *
 * <p>Flyway's auto-configuration is excluded for the same reason, and one more:
 * the schema is applied by the migration Job ({@code CommerceMigration}), under
 * the migration account, before any service starts. A service that migrated on
 * startup would apply DDL with an account that holds no DDL grant — it would
 * fail at boot — and would race its replicas for the same migration.
 */
@SpringBootApplication(exclude = {DataSourceAutoConfiguration.class,
        org.springframework.boot.autoconfigure.flyway.FlywayAutoConfiguration.class})
public class EdgeApplication {

    public static void main(String[] args) {
        SpringApplication.run(EdgeApplication.class, args);
    }
}
