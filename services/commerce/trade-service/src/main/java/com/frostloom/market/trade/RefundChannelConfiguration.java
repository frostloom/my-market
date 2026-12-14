package com.frostloom.market.trade;

import com.frostloom.market.trade.aftersale.ChannelRefusalException;
import com.frostloom.market.trade.aftersale.HttpRefundChannel;
import com.frostloom.market.trade.aftersale.RefundChannel;
import java.net.URI;
import java.time.Duration;
import java.util.concurrent.ConcurrentHashMap;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Selects the refund channel explicitly. Missing/none stays fail-closed; the
 * in-memory mock exists only for local end-to-end verification and never moves
 * real money.
 */
@Configuration
public class RefundChannelConfiguration {

    @Bean
    @ConditionalOnProperty(prefix = "commerce.refund", name = "channel",
            havingValue = "none", matchIfMissing = true)
    public RefundChannel unconfiguredRefundChannel() {
        return (requestId, amountCents, refundRef) -> {
            throw new ChannelRefusalException(
                    "no refund channel is configured; refund " + refundRef + " was not submitted");
        };
    }

    @Bean
    @ConditionalOnProperty(prefix = "commerce.refund", name = "channel", havingValue = "mock")
    public RefundChannel mockRefundChannel() {
        return new MockRefundChannel();
    }

    @Bean
    @ConditionalOnProperty(prefix = "commerce.refund", name = "channel", havingValue = "http")
    public RefundChannel httpRefundChannel(
            @Value("${commerce.refund.http.endpoint:}") String endpoint,
            @Value("${commerce.refund.http.secret:}") String secret,
            @Value("${commerce.refund.http.timeout-seconds:5}") long timeoutSeconds) {
        return new HttpRefundChannel(URI.create(endpoint), secret,
                Duration.ofSeconds(timeoutSeconds));
    }

    /** Process-local adapter with the same stable-reference idempotency as a real channel. */
    static final class MockRefundChannel implements RefundChannel {
        private final ConcurrentHashMap<String, Long> refunds = new ConcurrentHashMap<>();

        @Override
        public long refund(long requestId, long amountCents, String refundRef) {
            if (requestId <= 0 || amountCents <= 0 || refundRef == null || refundRef.isBlank()) {
                throw new IllegalArgumentException("refund request, amount and reference must be positive");
            }
            Long existing = refunds.putIfAbsent(refundRef, amountCents);
            if (existing != null && existing != amountCents) {
                throw new ChannelRefusalException(
                        "mock refund reference " + refundRef + " has a different amount");
            }
            return existing == null ? amountCents : existing;
        }
    }
}
