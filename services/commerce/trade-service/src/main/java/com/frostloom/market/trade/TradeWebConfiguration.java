package com.frostloom.market.trade;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.frostloom.market.catalog.ProductNameReader;
import com.frostloom.market.trade.checkout.BeneficiaryWorkspacePort;
import com.frostloom.market.trade.checkout.CartService;
import com.frostloom.market.trade.checkout.CheckoutService;
import com.frostloom.market.trade.checkout.CouponPort;
import com.frostloom.market.trade.checkout.JdbcBeneficiaryWorkspaceReader;
import com.frostloom.market.trade.checkout.JdbcCartRepository;
import com.frostloom.market.trade.checkout.JdbcCheckoutRepository;
import com.frostloom.market.trade.checkout.JdbcInventoryPort;
import com.frostloom.market.trade.checkout.JdbcOfferReader;
import com.frostloom.market.trade.checkout.JdbcShippingAddressReader;
import com.frostloom.market.trade.checkout.ShippingAddressReader;
import com.frostloom.market.trade.checkout.JdbcOutboxPort;
import com.frostloom.market.trade.checkout.LedgerCouponPort;
import com.frostloom.market.trade.inventory.InventoryLedgerService;
import com.frostloom.market.trade.order.JdbcOrderReader;
import com.frostloom.market.trade.payment.CallbackPayloads;
import com.frostloom.market.trade.payment.CallbackSignatures;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.util.OptionalLong;
import javax.sql.DataSource;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Wires the shopping application services over their JDBC adapters.
 *
 * <p>Everything here is conditional on a datasource. Without one the process
 * still starts, answers its probes and refuses business — the same fail-closed
 * shape as the payment wiring in {@link TradeConfiguration}.
 *
 * <p>Two adapters carry decisions worth stating here:
 *
 * <ul>
 *   <li>{@link JdbcOfferReader} reads the catalog with the {@code trade}
 *       account's read-only grant on {@code product} and {@code sku_price}. It
 *       is a grant, not a join: the catalog module keeps the write.
 *   <li>The beneficiary workspace comes from the buyer's mapping or the
 *       workspace named in the request, and Billing confirms an active OWNER
 *       before preview or confirm freezes it. An unresolvable or unauthorized
 *       target refuses an AI line before stock is reserved; physical goods
 *       proceed without a workspace.
 * </ul>
 */
@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class TradeWebConfiguration {

    @Bean
    public InventoryLedgerService inventoryLedger(DataSource dataSource) {
        return new InventoryLedgerService(dataSource);
    }

    @Bean
    public com.frostloom.market.trade.inventory.ShopInventoryReader shopInventoryReader(
            DataSource dataSource) {
        return new com.frostloom.market.trade.inventory.JdbcShopInventoryReader(dataSource);
    }

    @Bean
    public JdbcCartRepository cartRepository(DataSource dataSource) {
        return new JdbcCartRepository(dataSource);
    }

    @Bean
    public CartService cartService(JdbcCartRepository carts) {
        return new CartService(carts);
    }

    @Bean
    public JdbcOfferReader offerReader(DataSource dataSource) {
        return new JdbcOfferReader(dataSource);
    }

    /** The merchant's order read, scoped to the shop's own lines. */
    @Bean
    public com.frostloom.market.trade.order.ShopOverviewReader shopOverviewReader(
            DataSource dataSource) {
        return new com.frostloom.market.trade.order.JdbcShopOverviewReader(dataSource);
    }

    @Bean
    public com.frostloom.market.trade.order.JdbcShopOrderReader shopOrderReader(
            DataSource dataSource, ProductNameReader productNames) {
        return new com.frostloom.market.trade.order.JdbcShopOrderReader(dataSource, productNames);
    }

    /**
     * The merchant's hand-over.
     *
     * <p>Uses the same task store the worker does, so the SHIPPED state and the
     * waybill still commit together and a retried command converges.
     */
    @Bean
    public com.frostloom.market.trade.fulfillment.MerchantShipping merchantShipmentService(
            com.frostloom.market.trade.fulfillment.FulfillmentTaskRepository tasks,
            DataSource dataSource, Clock clock) {
        return new com.frostloom.market.trade.fulfillment.MerchantShipmentService(
                tasks, dataSource, clock);
    }

    @Bean
    public JdbcCheckoutRepository checkoutRepository(DataSource dataSource) {
        return new JdbcCheckoutRepository(dataSource);
    }

    @Bean
    public ShippingAddressReader shippingAddressReader(DataSource dataSource) {
        return new JdbcShippingAddressReader(dataSource);
    }

    @Bean
    public JdbcOutboxPort checkoutOutbox(DataSource dataSource) {
        return new JdbcOutboxPort(dataSource);
    }

    @Bean
    public JdbcInventoryPort checkoutInventory(InventoryLedgerService ledger) {
        return new JdbcInventoryPort(ledger);
    }

    /**
     * The buyer's AI workspace.
     *
     * <p>Trade holds a read-only grant on {@code ai_workspace_membership}; the
     * edge process is the writer. The mapping chooses a default candidate, and
     * Billing's access API confirms the verified buyer is still an active OWNER
     * of the chosen workspace. Missing Billing configuration or an unreachable
     * authority makes checkout fail closed with 503.
     */
    @Bean
    public JdbcBeneficiaryWorkspaceReader beneficiaryWorkspaces(DataSource dataSource,
            @Value("${commerce.billing.admin-url:}") String adminUrl,
            @Value("${commerce.billing.control-token:}") String controlToken) {
        return new JdbcBeneficiaryWorkspaceReader(dataSource,
                new com.frostloom.market.account.BillingWorkspaceClient(adminUrl, controlToken));
    }

    /**
     * The coupon ledger, as checkout sees it.
     *
     * <p>The ledger tables are Commerce Core's authority and Trade holds no
     * write grant on them. The adapter therefore talks to the ledger through
     * the edge account, which owns the core tables: the lock is written by the
     * authority, not by Trade on its behalf.
     *
     * <p>Without a configured ledger URL, checkout accepts no coupons and
     * refuses any coupon id rather than silently charging full price.
     */
    @Bean
    public CouponPort couponLedger(
            @Value("${commerce.coupons.ledger-url:}") String ledgerUrl,
            @Value("${commerce.coupons.ledger-username:commerce}") String username,
            @Value("${commerce.coupons.ledger-password:}") String password) {
        if (ledgerUrl.isBlank() || password.isBlank()) {
            return CouponPort.none();
        }
        return new LedgerCouponPort(couponLedgerService(ledgerUrl, username, password));
    }

    /**
     * The deployment's clock, for the coupon endpoints.
     *
     * <p>The welfare read and the claim's expiry checks must agree on "now":
     * a page that says a coupon is expired and a claim that accepts it would
     * both be true against different instants. One bean makes them one
     * judgement, and a test can replace it.
     */
    @Bean
    public Clock clock() {
        return Clock.systemUTC();
    }

    /**
     * The ledger's authority, shared by checkout and the welfare endpoints.
     *
     * <p>One service over one store, so a claim and a checkout lock are the same
     * rules against the same rows. Admission is {@code key -> true}: the Redis
     * gate is not part of this deployment yet, and a claim that is refused
     * because a gate that is not there said no would be a lie about the budget.
     * The database's conditional decrement is the real limit, and it is the one
     * that runs.
     *
     * <p>Conditional on the ledger connection like the read model: without one
     * this bean would hold a datasource that cannot connect, and the first
     * claim would report a connection failure as a coupon refusal.
     */
    @Bean
    @org.springframework.context.annotation.Conditional(CouponLedgerConfigured.class)
    public com.frostloom.market.marketing.CouponLedgerService couponLedgerService(
            @Value("${commerce.coupons.ledger-url:}") String ledgerUrl,
            @Value("${commerce.coupons.ledger-username:commerce}") String username,
            @Value("${commerce.coupons.ledger-password:}") String password) {
        org.springframework.jdbc.datasource.DriverManagerDataSource ledger =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        ledgerUrl, username, password);
        ledger.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return new com.frostloom.market.marketing.CouponLedgerService(
                new com.frostloom.market.marketing.JdbcCouponStore(ledger,
                        new com.frostloom.market.analytics.JdbcAnalyticsFactOutbox(ledger)),
                key -> true);
    }

    /**
     * The buyer's welfare read model.
     *
     * <p>Built over the same ledger connection the service writes with, so the
     * page's "what may I claim" and the claim's own checks read one database.
     *
     * <p>The controller is conditional on the same class: a page whose read
     * model is missing but whose claim still worked would show an empty
     * welfare list to a buyer who can claim, and a claim endpoint with no list
     * behind it cannot say what is offered.
     */
    @Bean
    @org.springframework.context.annotation.Conditional(CouponLedgerConfigured.class)
    public com.frostloom.market.marketing.CouponWelfare couponWelfare(
            @Value("${commerce.coupons.ledger-url:}") String ledgerUrl,
            @Value("${commerce.coupons.ledger-username:commerce}") String username,
            @Value("${commerce.coupons.ledger-password:}") String password) {
        return new com.frostloom.market.marketing.JdbcCouponWelfare(ledgerUrl, username, password);
    }

    @Bean
    @org.springframework.context.annotation.Conditional(CouponLedgerConfigured.class)
    public com.frostloom.market.marketing.CouponAdminRepository couponAdminRepository(
            @Value("${commerce.coupons.ledger-url:}") String ledgerUrl,
            @Value("${commerce.coupons.ledger-username:commerce}") String username,
            @Value("${commerce.coupons.ledger-password:}") String password) {
        return new com.frostloom.market.marketing.JdbcCouponAdminRepository(
                ledgerUrl, username, password);
    }

    @Bean
    public CheckoutService checkoutService(JdbcCartRepository carts, JdbcOfferReader offers,
            JdbcCheckoutRepository checkouts, JdbcInventoryPort inventory, JdbcOutboxPort outbox,
            BeneficiaryWorkspacePort workspaces, CouponPort coupons,
            com.frostloom.market.trade.analytics.TradeFactRecorder tradeFacts,
            CheckoutService.CheckoutTransactions checkoutTransactions,
            ShippingAddressReader shippingAddresses) {
        return new CheckoutService(carts, offers, checkouts, inventory, outbox, Clock.systemUTC(),
                workspaces, coupons, tradeFacts, checkoutTransactions, shippingAddresses);
    }

    @Bean
    public JdbcOrderReader orderReader(DataSource dataSource, ProductNameReader productNames) {
        return new JdbcOrderReader(dataSource, productNames);
    }

    @Bean
    public com.frostloom.market.trade.order.OrderTrackingReader orderTrackingReader(
            DataSource dataSource, ProductNameReader productNames) {
        return new com.frostloom.market.trade.order.JdbcOrderTrackingReader(dataSource, productNames);
    }

    /**
     * The callback signature checker.
     *
     * <p>The secret is the provider's, shared with the deployment (the Go BFF
     * reads the same {@code PAY_CALLBACK_SECRET}). A missing secret yields a
     * checker that refuses every callback, so a deployment that forgot it
     * refuses settlements loudly instead of accepting unsigned ones — the
     * endpoint stays reachable and answers 401, which the provider logs.
     */
    @Bean
    public CallbackSignatures callbackSignatures(
            @Value("${market.payment.callback-secret:}") String secret) {
        return secret.isBlank()
                ? CallbackSignatures.disabled()
                : new CallbackSignatures(secret.getBytes(StandardCharsets.UTF_8));
    }

    /** The provider's wire format, kept out of the controller. */
    @Bean
    public CallbackPayloads callbackPayloads(ObjectMapper json) {
        return new CallbackPayloads(json);
    }
}
