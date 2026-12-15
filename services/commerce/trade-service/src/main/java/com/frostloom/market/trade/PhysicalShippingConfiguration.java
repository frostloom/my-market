package com.frostloom.market.trade;

import com.frostloom.market.trade.fulfillment.HttpPhysicalShipPort;
import com.frostloom.market.trade.fulfillment.MockShippingClient;
import com.frostloom.market.trade.fulfillment.PhysicalShipPort;
import java.net.URI;
import java.time.Duration;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/** Selects the physical carrier explicitly and keeps missing configuration fail-closed. */
@Configuration
public class PhysicalShippingConfiguration {

    @Bean
    public PhysicalShipPort physicalShipPort(
            @Value("${commerce.shipping.channel:none}") String channel,
            @Value("${commerce.shipping.http.endpoint:}") String endpoint,
            @Value("${commerce.shipping.http.secret:}") String secret,
            @Value("${commerce.shipping.http.timeout-seconds:5}") long timeoutSeconds) {
        return switch (channel) {
            case "none" -> PhysicalShipPort.unconfigured();
            case "mock" -> new MockShippingClient();
            case "http" -> new HttpPhysicalShipPort(URI.create(endpoint), secret,
                    Duration.ofSeconds(timeoutSeconds));
            default -> throw new IllegalArgumentException(
                    "commerce.shipping.channel must be none, mock or http");
        };
    }
}
