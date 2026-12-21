package com.frostloom.market.trade;

import com.frostloom.market.trade.aftersale.AfterSaleService;
import com.frostloom.market.trade.aftersale.JdbcAfterSaleHistory;
import com.frostloom.market.trade.aftersale.JdbcAfterSaleQueue;
import com.frostloom.market.trade.aftersale.JdbcAfterSaleStore;
import com.frostloom.market.trade.aftersale.RefundChannel;
import com.frostloom.market.trade.checkout.CouponPort;
import com.frostloom.market.catalog.ProductNameReader;
import com.frostloom.market.trade.fulfillment.BillingControlPlaneConfigured;
import com.frostloom.market.trade.fulfillment.BillingPort;
import com.frostloom.market.trade.fulfillment.ControlPlaneTokenInterceptor;
import com.frostloom.market.trade.fulfillment.GrpcBillingClient;
import io.grpc.ManagedChannel;
import io.grpc.ManagedChannelBuilder;
import org.springframework.beans.factory.ObjectProvider;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.context.annotation.Import;

/**
 * Wires after-sale, and Billing only when a target is configured.
 *
 * <p>The service is always present: a request and a merchant's decision need no
 * Billing. An AI line's reversal does, and the executor fails closed without a
 * {@link BillingPort} rather than marking a reversal it never made.
 */
@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@Import(RefundChannelConfiguration.class)
public class AfterSaleConfiguration {

    @Bean
    public JdbcAfterSaleStore afterSaleStore(javax.sql.DataSource dataSource) {
        return new JdbcAfterSaleStore(dataSource);
    }

    /** The platform's read of the requests that are still work. */
    @Bean
    public JdbcAfterSaleQueue afterSaleQueue(javax.sql.DataSource dataSource,
            ProductNameReader productNames) {
        return new JdbcAfterSaleQueue(dataSource, productNames);
    }

    /** The buyer and shop reads of after-sale history, including finished requests. */
    @Bean
    public JdbcAfterSaleHistory afterSaleHistory(javax.sql.DataSource dataSource,
            ProductNameReader productNames) {
        return new JdbcAfterSaleHistory(dataSource, productNames);
    }

    @Bean
    public AfterSaleService afterSaleService(JdbcAfterSaleStore store, RefundChannel channel,
            com.frostloom.market.merchant.ShopMembershipService memberships,
            ObjectProvider<BillingPort> billing,
            com.frostloom.market.trade.analytics.TradeFactRecorder tradeFacts,
            ObjectProvider<CouponPort> coupons) {
        return new AfterSaleService(store, store, channel,
                billing.getIfAvailable(UnconfiguredBilling::new), memberships, tradeFacts,
                store::inTransaction, coupons.getIfAvailable(CouponPort::none));
    }

    /** Retries coupon compensation intents the ledger has not confirmed yet. */
    @Bean
    public AfterSaleCouponCompensationSweep afterSaleCouponCompensationSweep(
            AfterSaleService afterSales) {
        return new AfterSaleCouponCompensationSweep(afterSales);
    }

    /** The coupon compensation sweep's tick. */
    public static final class AfterSaleCouponCompensationSweep {
        private final AfterSaleService afterSales;

        AfterSaleCouponCompensationSweep(AfterSaleService afterSales) {
            this.afterSales = afterSales;
        }

        @org.springframework.scheduling.annotation.Scheduled(
                fixedDelayString = "${commerce.trade.coupon-compensation-sweep-ms:5000}")
        public void run() {
            afterSales.compensatePendingCoupons(100);
        }
    }

    /**
     * Shop membership, read through the {@code trade} account's read-only grant.
     *
     * <p>The membership is core's data; trade only reads it, per request, to
     * decide whether the verified subject may act for the line's shop. It is
     * never cached and never copied into a token, which is what makes removing
     * a member take effect on the next call.
     */
    @Bean
    public com.frostloom.market.merchant.ShopMembershipService shopMemberships(
            javax.sql.DataSource dataSource) {
        org.springframework.jdbc.core.JdbcTemplate jdbc =
                new org.springframework.jdbc.core.JdbcTemplate(dataSource);
        // Trade reads memberships; it never grants them. The port's default
        // grant refuses loudly, so a call that should have gone to the edge
        // fails here instead of appearing to succeed.
        return new com.frostloom.market.merchant.ShopMembershipService((subjectId, shopId) -> jdbc
                .query("SELECT subject_id, shop_id, role FROM commerce.shop_membership"
                                + " WHERE subject_id = ? AND shop_id = ?",
                        (rs, rowNum) -> new com.frostloom.market.account.ShopMembership(
                                rs.getString("subject_id"), rs.getLong("shop_id"),
                                rs.getString("role")),
                        subjectId, shopId)
                .stream()
                .findFirst());
    }

    /**
     * Billing over gRPC, when a target and its control token are both
     * configured.
     *
     * <p>Without a target there is nothing to call; the service's physical path
     * still works, and an AI reversal is refused instead of pretended. Without
     * the token, Billing refuses every call with {@code UNAUTHENTICATED} — a
     * status the executor cannot tell from a lost response — so half the pair
     * is treated as none of it.
     */
    @Bean(destroyMethod = "close")
    @org.springframework.context.annotation.Conditional(BillingControlPlaneConfigured.class)
    public GrpcBillingClient billingClient(
            @Value("${commerce.billing.target}") String target,
            @Value("${commerce.billing.control-token}") String controlToken) {
        ManagedChannel channel = ManagedChannelBuilder.forTarget(target)
                .intercept(new ControlPlaneTokenInterceptor(controlToken))
                .usePlaintext()
                .build();
        return new GrpcBillingClient(channel);
    }

    /** The port used when no Billing is configured: every call is a refusal. */
    static final class UnconfiguredBilling implements BillingPort {
        @Override
        public CreditOutcome credit(long tenantId, long amountCents,
                com.frostloom.market.trade.fulfillment.FulfillmentRef ref) {
            throw refusal();
        }

        @Override
        public SubscriptionOutcome activateSubscription(long tenantId, long planId,
                com.frostloom.market.trade.fulfillment.FulfillmentRef ref) {
            throw refusal();
        }

        @Override
        public RefundOutcome refund(long tenantId, long amountCents, String refundRef) {
            throw refusal();
        }

        @Override
        public CancellationOutcome cancelSubscription(long tenantId, String cancelRef) {
            throw refusal();
        }

        private static com.frostloom.market.trade.fulfillment.BillingRefusalException refusal() {
            return new com.frostloom.market.trade.fulfillment.BillingRefusalException(
                    "no Billing target is configured; the call was not made", null);
        }
    }
}
