package com.frostloom.market.trade.analytics;

import org.springframework.context.annotation.Condition;
import org.springframework.context.annotation.ConditionContext;
import org.springframework.core.type.AnnotatedTypeMetadata;

/** True only when the analytics Kafka bootstrap servers are configured. */
public final class AnalyticsKafkaConfigured implements Condition {

    static final String BROKERS = "commerce.analytics.kafka-brokers";

    @Override
    public boolean matches(ConditionContext context, AnnotatedTypeMetadata metadata) {
        String brokers = context.getEnvironment().getProperty(BROKERS);
        return brokers != null && !brokers.isBlank();
    }
}
