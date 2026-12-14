package com.frostloom.market.trade.aftersale;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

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
}
