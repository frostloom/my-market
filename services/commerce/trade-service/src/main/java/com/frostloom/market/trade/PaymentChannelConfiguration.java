package com.frostloom.market.trade;

import com.frostloom.market.trade.payment.HttpPaymentChannel;
import com.frostloom.market.trade.payment.MockPaymentChannel;
import com.frostloom.market.trade.payment.PaymentChannel;
import java.net.URI;
import java.time.Duration;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/** Selects the outbound payment channel explicitly and keeps missing configuration fail-closed. */
@Configuration
public class PaymentChannelConfiguration {

    @Bean
    public PaymentChannel paymentChannel(
            @Value("${commerce.payment.channel:none}") String channel,
            @Value("${commerce.payment.http.endpoint:}") String endpoint,
            @Value("${commerce.payment.http.secret:}") String secret,
            @Value("${commerce.payment.http.timeout-seconds:5}") long timeoutSeconds) {
        return switch (channel) {
            case "none" -> PaymentChannel.none();
            case "mock" -> new MockPaymentChannel();
            case "http" -> new HttpPaymentChannel(URI.create(endpoint), secret,
                    Duration.ofSeconds(timeoutSeconds));
            default -> throw new IllegalArgumentException(
                    "commerce.payment.channel must be none, mock or http");
        };
    }
}
