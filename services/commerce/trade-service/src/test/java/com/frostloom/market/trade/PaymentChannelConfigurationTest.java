package com.frostloom.market.trade;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertInstanceOf;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.trade.payment.HttpPaymentChannel;
import com.frostloom.market.trade.payment.PaymentChannel;
import com.frostloom.market.trade.payment.PaymentChannelRefusalException;
import org.junit.jupiter.api.Test;
import org.springframework.boot.test.context.runner.ApplicationContextRunner;

class PaymentChannelConfigurationTest {

    private final ApplicationContextRunner context = new ApplicationContextRunner()
            .withUserConfiguration(PaymentChannelConfiguration.class);

    @Test
    void missingConfigurationMakesNoOutboundPaymentRequest() {
        context.run(app -> {
            PaymentChannel channel = app.getBean(PaymentChannel.class);
            PaymentChannel.Instruction instruction = channel.create(17, 1990, "payment:17");
            assertNull(instruction.provider());
            assertNull(instruction.providerTradeNo());
            assertNull(instruction.payUrl());
        });
    }

    @Test
    void explicitMockChannelIsIdempotentAndRejectsAmountConflict() {
        context.withPropertyValues("commerce.payment.channel=mock").run(app -> {
            PaymentChannel channel = app.getBean(PaymentChannel.class);

            PaymentChannel.Instruction first = channel.create(17, 1990, "payment:17");
            PaymentChannel.Instruction replay = channel.create(17, 1990, "payment:17");
            assertEquals("mock", first.provider());
            assertEquals(first, replay);
            assertThrows(PaymentChannelRefusalException.class,
                    () -> channel.create(17, 1991, "payment:17"));
        });
    }

    @Test
    void unknownChannelFailsStartupInsteadOfFallingBack() {
        context.withPropertyValues("commerce.payment.channel=guess").run(app ->
                assertNotNull(app.getStartupFailure()));
    }

    @Test
    void httpChannelWithoutEndpointFailsClosed() {
        context.withPropertyValues("commerce.payment.channel=http").run(app ->
                assertNotNull(app.getStartupFailure()));
    }

    @Test
    void explicitHttpChannelBuildsTheSignedAdapter() {
        context.withPropertyValues(
                        "commerce.payment.channel=http",
                        "commerce.payment.http.endpoint=http://127.0.0.1:1/pay",
                        "commerce.payment.http.secret=payment-secret",
                        "commerce.payment.http.timeout-seconds=2")
                .run(app -> assertInstanceOf(HttpPaymentChannel.class,
                        app.getBean(PaymentChannel.class)));
    }
}
