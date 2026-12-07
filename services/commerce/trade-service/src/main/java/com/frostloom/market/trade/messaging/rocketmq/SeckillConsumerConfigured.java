package com.frostloom.market.trade.messaging.rocketmq;

import org.springframework.context.annotation.Condition;
import org.springframework.context.annotation.ConditionContext;
import org.springframework.core.type.AnnotatedTypeMetadata;

/**
 * True only when the seckill consumer is explicitly switched on.
 *
 * <p>Two things must both hold: a Proxy endpoint, and
 * {@code rocketmq.seckill-consumer-enabled=true}. The second is deliberately
 * not defaulted — the old consumer still owns the topic, and starting Java
 * before the entry switch would give two implementations of the same command.
 *
 * <p>A custom condition rather than {@code @ConditionalOnProperty} because the
 * endpoint arrives through an empty-by-default environment variable, and a
 * present-but-empty key counts as configured to the stock annotation.
 */
public final class SeckillConsumerConfigured implements Condition {

    @Override
    public boolean matches(ConditionContext context, AnnotatedTypeMetadata metadata) {
        String endpoints = context.getEnvironment().getProperty("rocketmq.endpoints");
        String enabled = context.getEnvironment().getProperty("rocketmq.seckill-consumer-enabled");
        return endpoints != null && !endpoints.isBlank() && Boolean.parseBoolean(enabled);
    }
}
