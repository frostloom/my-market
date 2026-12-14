package com.frostloom.market.trade.aftersale;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertInstanceOf;
import static org.junit.jupiter.api.Assertions.assertNotNull;

import com.frostloom.market.trade.RefundChannelConfiguration;
import org.junit.jupiter.api.Test;
import org.springframework.boot.test.context.runner.ApplicationContextRunner;

class RefundChannelConfigurationTest {

    private final ApplicationContextRunner context = new ApplicationContextRunner()
            .withUserConfiguration(RefundChannelConfiguration.class);

    @Test
    void missingConfigurationRefusesEveryRefund() {
        context.run(app -> {
            RefundChannel channel = app.getBean(RefundChannel.class);
            assertThrows(ChannelRefusalException.class,
                    () -> channel.refund(1, 100, "refund-1"));
        });
    }

    @Test
    void explicitMockChannelIsIdempotentAndRejectsAmountConflict() {
        context.withPropertyValues("commerce.refund.channel=mock").run(app -> {
            RefundChannel channel = app.getBean(RefundChannel.class);

            assertEquals(100, channel.refund(1, 100, "refund-1"));
            assertEquals(100, channel.refund(2, 100, "refund-1"));
            assertThrows(ChannelRefusalException.class,
                    () -> channel.refund(3, 101, "refund-1"));
        });
    }

    @Test
    void unknownChannelDoesNotFallBack() {
        context.withPropertyValues("commerce.refund.channel=real-provider-guess").run(app ->
                assertEquals(0, app.getBeansOfType(RefundChannel.class).size()));
    }

    @Test
    void httpChannelWithoutEndpointFailsClosed() {
        context.withPropertyValues("commerce.refund.channel=http").run(app ->
                assertNotNull(app.getStartupFailure()));
    }

    @Test
    void explicitHttpChannelBuildsTheSignedAdapter() {
        context.withPropertyValues(
                        "commerce.refund.channel=http",
                        "commerce.refund.http.endpoint=http://127.0.0.1:1/refund",
                        "commerce.refund.http.secret=refund-secret",
                        "commerce.refund.http.timeout-seconds=2")
                .run(app -> assertInstanceOf(HttpRefundChannel.class,
                        app.getBean(RefundChannel.class)));
    }
}
