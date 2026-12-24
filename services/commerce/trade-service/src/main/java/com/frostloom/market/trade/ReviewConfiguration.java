package com.frostloom.market.trade;

import com.frostloom.market.governance.JdbcReportStore;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.review.JdbcReviewStore;
import com.frostloom.market.review.ReviewEntitlementService;
import com.frostloom.market.social.JdbcCustomerSocialStore;
import com.frostloom.market.trade.review.JdbcDeliveryStore;
import com.frostloom.market.trade.review.JdbcPurchasedLinePort;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Wires reviews and delivery confirmations into the trade context.
 *
 * <p>Reviews live here, not in the edge, because the entitlement is keyed by
 * Trade's delivered-line fact. The adapter reads Trade's own tables, so this is
 * a read of one authority by itself — the cross-schema join the architecture
 * forbids would be the alternative.
 *
 * <p>The review tables are Commerce Core's. Trade reaches them through the same
 * ledger connection the coupon wiring uses — the {@code commerce} account, which
 * owns the core tables — because Trade's own account holds no write grant on
 * them. Without that connection the endpoints are not registered at all: a
 * review store with no address would answer every request with a connection
 * failure dressed as a refusal.
 *
 * <p>The audit trail is the governance store, which already writes
 * {@code governance_audit}. A moderation decision with no audit entry cannot be
 * appealed against, so the same bean that records reports records reviews.
 */
@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class ReviewConfiguration {

    /** Reads the delivered-line fact from Trade's own tables. */
    @Bean
    public JdbcPurchasedLinePort purchasedLinePort(DataSource dataSource) {
        return new JdbcPurchasedLinePort(dataSource);
    }

    /** Records a buyer's receipt, which is what makes a line reviewable. */
    @Bean
    public JdbcDeliveryStore deliveryStore(DataSource dataSource,
            com.frostloom.market.trade.analytics.TradeFactRecorder tradeFacts) {
        return new JdbcDeliveryStore(dataSource, tradeFacts);
    }

    /**
     * The review store, over the core schema's connection.
     *
     * <p>Conditional on the ledger connection for the same reason the coupon
     * beans are: the trade account cannot write {@code review}, and a store
     * built without a reachable URL would fail on the first request rather than
     * being absent from the context.
     */
    @Bean
    @org.springframework.context.annotation.Conditional(CouponLedgerConfigured.class)
    public JdbcReviewStore reviewStore(
            @org.springframework.beans.factory.annotation.Value("${commerce.coupons.ledger-url:}") String url,
            @org.springframework.beans.factory.annotation.Value("${commerce.coupons.ledger-username:commerce}") String username,
            @org.springframework.beans.factory.annotation.Value("${commerce.coupons.ledger-password:}") String password) {
        org.springframework.jdbc.datasource.DriverManagerDataSource ledger =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        url, username, password);
        ledger.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return new JdbcReviewStore(ledger,
                new com.frostloom.market.analytics.JdbcAnalyticsFactOutbox(ledger));
    }

    /** Votes, replies, follows and footprints over the core schema's connection. */
    @Bean
    @org.springframework.context.annotation.Conditional(CouponLedgerConfigured.class)
    public JdbcCustomerSocialStore customerSocialStore(
            @org.springframework.beans.factory.annotation.Value("${commerce.coupons.ledger-url:}") String url,
            @org.springframework.beans.factory.annotation.Value("${commerce.coupons.ledger-username:commerce}") String username,
            @org.springframework.beans.factory.annotation.Value("${commerce.coupons.ledger-password:}") String password) {
        org.springframework.jdbc.datasource.DriverManagerDataSource ledger =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        url, username, password);
        ledger.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return new JdbcCustomerSocialStore(ledger);
    }

    /**
     * The audit trail reviews write to.
     *
     * <p>One store for governance and reviews: both write the same append-only
     * table, and a second connection would let the two disagree about whether an
     * entry was recorded.
     */
    @Bean
    @org.springframework.context.annotation.Conditional(CouponLedgerConfigured.class)
    public JdbcReportStore governanceAudit(
            @org.springframework.beans.factory.annotation.Value("${commerce.coupons.ledger-url:}") String url,
            @org.springframework.beans.factory.annotation.Value("${commerce.coupons.ledger-username:commerce}") String username,
            @org.springframework.beans.factory.annotation.Value("${commerce.coupons.ledger-password:}") String password) {
        org.springframework.jdbc.datasource.DriverManagerDataSource source =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(url, username,
                        password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return new JdbcReportStore(source);
    }

    /**
     * The operator's fulfilment queue.
     *
     * <p>Its reads are Trade's own tables, so it needs nothing but the
     * datasource; its one write is audited, which is why it is conditional on
     * the ledger connection too. A queue that could revive a unit without
     * recording who asked would be a second attempt at moving money with no
     * trace of the decision.
     */
    @Bean
    public com.frostloom.market.trade.fulfillment.JdbcFulfillmentQueue fulfillmentQueue(
            DataSource dataSource) {
        return new com.frostloom.market.trade.fulfillment.JdbcFulfillmentQueue(dataSource);
    }

    @Bean
    @org.springframework.context.annotation.Conditional(CouponLedgerConfigured.class)
    public com.frostloom.market.trade.fulfillment.FulfillmentQueueService fulfillmentQueueService(
            com.frostloom.market.trade.fulfillment.JdbcFulfillmentQueue queue,
            JdbcReportStore governanceAudit) {
        return new com.frostloom.market.trade.fulfillment.FulfillmentQueueService(queue,
                governanceAudit, java.time.Clock.systemUTC());
    }

    /**
     * Review entitlement: the purchase fact, membership and audit.
     *
     * <p>Membership is the trade account's read of {@code shop_membership},
     * which it is already granted; the service checks it against the review's
     * own shop on every reply.
     */
    @Bean
    @org.springframework.context.annotation.Conditional(CouponLedgerConfigured.class)
    public ReviewEntitlementService reviewEntitlementService(JdbcReviewStore reviewStore,
            JdbcPurchasedLinePort purchases, ShopMembershipService memberships,
            JdbcReportStore governanceAudit) {
        return new ReviewEntitlementService(reviewStore, purchases, memberships, governanceAudit);
    }
}
