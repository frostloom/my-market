package com.frostloom.market.trade.messaging.rocketmq;

import org.springframework.context.annotation.Condition;
import org.springframework.context.annotation.ConditionContext;
import org.springframework.core.type.AnnotatedTypeMetadata;

/**
 * Matches only when {@code rocketmq.endpoints} names something.
 *
 * <p>{@code @ConditionalOnProperty} treats a key that is present but empty as
 * configured, which is exactly the state a template's
 * {@code ${ROCKETMQ_ENDPOINTS:}} produces. That would build a client with no
 * address and fail the context. This condition asks the question the wiring
 * actually needs: is there an endpoint?
 */
public final class RocketMqEndpointConfigured implements Condition {

    @Override
    public boolean matches(ConditionContext context, AnnotatedTypeMetadata metadata) {
        String endpoints = context.getEnvironment().getProperty("rocketmq.endpoints");
        return endpoints != null && !endpoints.isBlank();
    }
}
