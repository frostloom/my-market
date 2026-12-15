package com.frostloom.market.trade;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertInstanceOf;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.trade.fulfillment.FulfillmentRef;
import com.frostloom.market.trade.fulfillment.HttpPhysicalShipPort;
import com.frostloom.market.trade.fulfillment.PhysicalShipPort;
import com.frostloom.market.trade.fulfillment.ShipmentUnavailableException;
import org.junit.jupiter.api.Test;
import org.springframework.boot.test.context.runner.ApplicationContextRunner;

class PhysicalShippingConfigurationTest {

    private final ApplicationContextRunner context = new ApplicationContextRunner()
            .withUserConfiguration(PhysicalShippingConfiguration.class);

    @Test
    void missingConfigurationRefusesEveryShipment() {
        context.run(app -> {
            PhysicalShipPort port = app.getBean(PhysicalShipPort.class);
            assertThrows(ShipmentUnavailableException.class,
                    () -> port.ship(1, 2, 1, new FulfillmentRef("PHYSICAL", 1, 2)));
        });
    }

    @Test
    void explicitMockCarrierIsIdempotentByShipmentReference() {
        context.withPropertyValues("commerce.shipping.channel=mock").run(app -> {
            PhysicalShipPort port = app.getBean(PhysicalShipPort.class);
            FulfillmentRef reference = new FulfillmentRef("PHYSICAL", 1, 2);

            assertEquals("MOCK-1-2-1", port.ship(1, 2, 1, reference));
            assertEquals("MOCK-1-2-1", port.ship(1, 2, 1, reference));
        });
    }

    @Test
    void unknownCarrierFailsStartupInsteadOfFallingBack() {
        context.withPropertyValues("commerce.shipping.channel=guess").run(app ->
                assertNotNull(app.getStartupFailure()));
    }

    @Test
    void httpCarrierWithoutEndpointFailsClosed() {
        context.withPropertyValues("commerce.shipping.channel=http").run(app ->
                assertNotNull(app.getStartupFailure()));
    }

    @Test
    void explicitHttpCarrierBuildsTheSignedAdapter() {
        context.withPropertyValues(
                        "commerce.shipping.channel=http",
                        "commerce.shipping.http.endpoint=http://127.0.0.1:1/ship",
                        "commerce.shipping.http.secret=shipping-secret",
                        "commerce.shipping.http.timeout-seconds=2")
                .run(app -> assertInstanceOf(HttpPhysicalShipPort.class,
                        app.getBean(PhysicalShipPort.class)));
    }
}
