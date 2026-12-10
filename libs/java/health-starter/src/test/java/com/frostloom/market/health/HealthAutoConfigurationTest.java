package com.frostloom.market.health;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import javax.sql.DataSource;
import org.junit.jupiter.api.Test;
import org.springframework.boot.autoconfigure.AutoConfigurations;
import org.springframework.boot.test.context.runner.ApplicationContextRunner;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.http.HttpStatus;

/**
 * The starter has to find the datasource the host service built, and stay out
 * of the way when there is none.
 *
 * <p>This is the wiring half of {@link ConnectivityReadinessTest}: that test
 * proves the indicator behaves, this one proves the context actually gets one.
 * The services create their own {@code DataSource} beans conditionally on a URL,
 * so a starter that required one would refuse to start without a database —
 * exactly the crash-loop the health surface exists to avoid.
 */
class HealthAutoConfigurationTest {

    private final ApplicationContextRunner runner = new ApplicationContextRunner()
            .withConfiguration(AutoConfigurations.of(HealthAutoConfiguration.class))
            .withPropertyValues("commerce.health.required-config-keys=spring.datasource.url");

    @Test
    void readinessIsUpWhenTheHostServiceHasAReachableDatasource() {
        runner.withUserConfiguration(ReachableDatasource.class)
                .withPropertyValues("spring.datasource.url=jdbc:mysql://db:3306/commerce")
                .run(context -> assertEquals(HttpStatus.OK,
                        context.getBean(HealthController.class).readiness().getStatusCode()));
    }

    @Test
    void readinessIs503WhenTheHostServiceHasAnUnreachableDatasource() {
        runner.withUserConfiguration(UnreachableDatasource.class)
                .withPropertyValues("spring.datasource.url=jdbc:mysql://db:3306/commerce")
                .run(context -> assertEquals(HttpStatus.SERVICE_UNAVAILABLE,
                        context.getBean(HealthController.class).readiness().getStatusCode()));
    }

    @Test
    void aServiceWithoutADatasourceStillStartsAndAnswersReadiness() {
        // Core builds its sources inside its repositories and has none in the
        // context. The starter must not turn that into a startup failure.
        runner.withPropertyValues("spring.datasource.url=jdbc:mysql://db:3306/commerce")
                .run(context -> {
                    assertTrue(context.getStartupFailure() == null,
                            "the context failed to start: " + context.getStartupFailure());
                    assertEquals(HttpStatus.OK,
                            context.getBean(HealthController.class).readiness().getStatusCode());
                });
    }

    @Configuration(proxyBeanMethods = false)
    static class ReachableDatasource {
        @Bean
        DataSource dataSource() {
            return TestDataSources.reachable();
        }
    }

    @Configuration(proxyBeanMethods = false)
    static class UnreachableDatasource {
        @Bean
        DataSource dataSource() {
            return TestDataSources.unreachable();
        }
    }
}
