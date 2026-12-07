package com.frostloom.market.trade.fulfillment;

import org.springframework.context.annotation.Condition;
import org.springframework.context.annotation.ConditionContext;
import org.springframework.core.type.AnnotatedTypeMetadata;

/**
 * True only when Billing's target <em>and</em> control token are both set.
 *
 * <p>The two are a pair. A target without a token produces a client that
 * Billing refuses on every call with {@code UNAUTHENTICATED}, and because that
 * status is indistinguishable from "the server never saw it", the executor
 * records each refusal as an unknown outcome and retries forever. Wiring
 * neither is honest; wiring half is a loop.
 *
 * <p>Spring's {@code @ConditionalOnProperty} cannot express this: a key that is
 * present but empty counts as configured, and both values are injected from
 * empty-by-default environment variables.
 */
public final class BillingControlPlaneConfigured implements Condition {

    static final String TARGET = "commerce.billing.target";
    static final String TOKEN = "commerce.billing.control-token";

    @Override
    public boolean matches(ConditionContext context, AnnotatedTypeMetadata metadata) {
        return configured(context.getEnvironment().getProperty(TARGET))
                && configured(context.getEnvironment().getProperty(TOKEN));
    }

    private static boolean configured(String value) {
        return value != null && !value.isBlank();
    }
}
