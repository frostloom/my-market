package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.AfterSaleConfiguration;
import com.frostloom.market.trade.TradeAnalyticsConfiguration;
import com.frostloom.market.trade.TradeConfiguration;
import org.junit.jupiter.api.Test;
import org.springframework.boot.test.context.runner.ApplicationContextRunner;

/**
 * Fail-closed wiring for fulfilment.
 *
 * <p>An AI grant needs both a Billing target and its control token. Half of
 * that pair is not a degraded configuration, it is a broken one: a client that
 * dials Billing without the token is refused on every call, and the executor
 * would record those refusals as unknown outcomes and retry forever. So the
 * pair is all-or-nothing, and the worker is only registered when it can act.
 */
class FulfillmentWiringTest {

    private final ApplicationContextRunner context = new ApplicationContextRunner()
            .withUserConfiguration(TradeConfiguration.class, AfterSaleConfiguration.class,
                    TradeAnalyticsConfiguration.class)
            .withPropertyValues(
                    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/trade",
                    "spring.datasource.username=trade",
                    "spring.datasource.password=trade");

    @Test
    void noBillingTargetMeansNoBillingClientAndNoWorker() {
        context.run(app -> {
            assertFalse(app.containsBean("billingClient"), "no target, no client");
            assertFalse(app.containsBean("fulfillmentWorker"), "no Billing, no AI execution");
        });
    }

    @Test
    void aBillingTargetWithoutATokenIsRefusedRatherThanWired() {
        context.withPropertyValues("commerce.billing.target=127.0.0.1:9090").run(app -> {
            assertFalse(app.containsBean("billingClient"),
                    "a client without the control token would be refused on every call");
            assertFalse(app.containsBean("fulfillmentWorker"));
        });
    }

    @Test
    void aTargetAndTokenWireTheBillingClientAndTheWorker() {
        context.withPropertyValues(
                "commerce.billing.target=127.0.0.1:9090",
                "commerce.billing.control-token=control-token").run(app -> {
                    assertTrue(app.containsBean("billingClient"));
                    assertTrue(app.containsBean("fulfillmentWorker"),
                            "with a working Billing the worker is registered");
                });
    }
}
