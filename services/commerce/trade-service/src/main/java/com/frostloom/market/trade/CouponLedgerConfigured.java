package com.frostloom.market.trade;

import org.springframework.context.annotation.Condition;
import org.springframework.context.annotation.ConditionContext;
import org.springframework.core.type.AnnotatedTypeMetadata;

/**
 * True only when the coupon ledger names a connection and its credential.
 *
 * <p>The ledger's tables are Commerce Core's authority and Trade holds no write
 * grant on them, so the trade process reaches them through the ledger URL the
 * deployment supplies (the edge account, which owns the core tables). Without
 * one there is nowhere to claim against, and a controller wired anyway would
 * answer 500s to every coupon request.
 *
 * <p>The password is part of the condition, not checked later: a URL with no
 * credential produces a datasource that cannot connect, and the first request
 * would report a connection failure as a coupon refusal.
 *
 * <p>{@code @ConditionalOnProperty} is not used because its key is injected
 * from an empty-by-default environment variable: present-but-empty counts as
 * configured, which is exactly the state that would build a datasource with no
 * address.
 */
public final class CouponLedgerConfigured implements Condition {

    static final String LEDGER_URL = "commerce.coupons.ledger-url";
    static final String LEDGER_PASSWORD = "commerce.coupons.ledger-password";

    @Override
    public boolean matches(ConditionContext context, AnnotatedTypeMetadata metadata) {
        return configured(context.getEnvironment().getProperty(LEDGER_URL))
                && configured(context.getEnvironment().getProperty(LEDGER_PASSWORD));
    }

    private static boolean configured(String value) {
        return value != null && !value.isBlank();
    }
}
