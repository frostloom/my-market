package com.frostloom.market.trade;

import com.frostloom.market.catalog.JdbcProductNameReader;
import com.frostloom.market.catalog.ProductNameReader;
import com.frostloom.market.trade.fulfillment.BillingControlPlaneConfigured;
import com.frostloom.market.trade.fulfillment.BillingPort;
import com.frostloom.market.trade.fulfillment.FulfillmentExecutor;
import com.frostloom.market.trade.fulfillment.FulfillmentScheduler;
import com.frostloom.market.trade.fulfillment.FulfillmentWorker;
import com.frostloom.market.trade.fulfillment.JdbcFulfillmentStore;
import com.frostloom.market.trade.fulfillment.PhysicalShipPort;
import com.frostloom.market.trade.payment.DeadlineWorker;
import com.frostloom.market.trade.payment.JdbcPaymentStore;
import com.frostloom.market.trade.payment.PaymentChannel;
import com.frostloom.market.trade.payment.PaymentService;
import java.time.Clock;
import java.time.Duration;
import javax.sql.DataSource;
import org.springframework.beans.factory.ObjectProvider;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.scheduling.annotation.EnableScheduling;
import org.springframework.scheduling.annotation.Scheduled;

/**
 * Wires payment, the deadline sweep and the fulfilment worker into the trade
 * context.
 *
 * <p>The services are plain classes: their rules are unit-tested without a
 * container, and this configuration is the only place that knows about Spring.
 *
 * <p>Everything here is conditional on {@code spring.datasource.url}. Without a
 * database the process still starts and answers its readiness probe DOWN; it
 * simply has no payment beans until there is somewhere to write. That is the
 * same fail-closed shape as the edge service's onboarding wiring.
 *
 * <p>The deadline sweep is the durability floor. A delayed RocketMQ message
 * only wakes a worker sooner; the sweep finds a due row even when no message
 * ever arrived. The fulfilment sweep has the same shape.
 *
 * <p>The outbox relay is not registered here: it lives in
 * {@code RocketMqConfiguration}, which knows about the broker. A relay without
 * a broker must not be simulated — an always-failing sender would make the
 * sweep spin, and a permissive one would mark rows SENT that no broker ever
 * saw. Without an endpoint, rows stay PENDING, which is the honest state.
 */
@Configuration
@EnableScheduling
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class TradeConfiguration {

    /**
     * A pooled datasource, built lazily.
     *
     * <p>It was a {@code DriverManagerDataSource}, which opens a connection per
     * {@code getConnection()} and closes it again: one {@code GET /api/cart}
     * opened five, and every JDBC call paid a TCP connect and an auth handshake.
     * At 200 ms of link latency that turned a 15 ms read into 6 s and a
     * checkout into 33 s.
     *
     * <p>Hikari does not dial at construction, which is what lets the process
     * boot with MySQL down and answer readiness 503 instead of crash-looping.
     * The connect timeout is short for the same reason the readiness probe is:
     * a refused or blackholed database must fail a request promptly rather than
     * hold the probe for the driver's default half minute.
     */
    @Bean
    public DataSource dataSource(
            @Value("${spring.datasource.url}") String url,
            @Value("${spring.datasource.username:}") String username,
            @Value("${spring.datasource.password:}") String password) {
        com.zaxxer.hikari.HikariConfig config = new com.zaxxer.hikari.HikariConfig();
        config.setJdbcUrl(url);
        config.setUsername(username);
        config.setPassword(password);
        config.setDriverClassName("com.mysql.cj.jdbc.Driver");
        config.setMaximumPoolSize(10);
        config.setMinimumIdle(1);
        config.setConnectionTimeout(2_000);
        config.setInitializationFailTimeout(-1);
        config.setPoolName("trade");
        return new com.zaxxer.hikari.HikariDataSource(config);
    }

    /** The catalog's read-only product-label seam, shared by the Trade read models. */
    @Bean
    public ProductNameReader productNameReader(DataSource dataSource) {
        return new JdbcProductNameReader(dataSource);
    }

    @Bean
    public JdbcPaymentStore paymentStore(DataSource dataSource) {
        return new JdbcPaymentStore(dataSource);
    }

    @Bean
    public JdbcFulfillmentStore fulfillmentStore(DataSource dataSource,
            com.frostloom.market.trade.analytics.TradeFactRecorder tradeFacts) {
        return new JdbcFulfillmentStore(dataSource, tradeFacts);
    }

    @Bean
    public FulfillmentScheduler fulfillmentScheduler(DataSource dataSource, JdbcFulfillmentStore store) {
        return new FulfillmentScheduler(dataSource, store);
    }

    @Bean
    public PaymentService paymentService(JdbcPaymentStore store, FulfillmentScheduler scheduler,
            org.springframework.beans.factory.ObjectProvider<
                    com.frostloom.market.trade.checkout.CouponPort> coupons,
            ObjectProvider<PaymentChannel> paymentChannel,
            com.frostloom.market.trade.analytics.TradeFactRecorder tradeFacts) {
        // Scheduling runs inside the settlement's transaction: a paid checkout
        // and its tasks commit together or not at all.
        store.setFulfillmentScheduler(scheduler::schedulePaidCheckout);
        // Settlement redeems the checkout's coupons and a deadline-close gives
        // them back, both under the confirm command that locked them. The port
        // is optional: a process with no ledger wired (no coupon URL, or no web
        // configuration at all) still settles payments, it just has no coupons
        // to redeem.
        com.frostloom.market.trade.checkout.CouponPort ledger =
                coupons.getIfAvailable(com.frostloom.market.trade.checkout.CouponPort::none);
        return new PaymentService(store, store, store, store, store::inTransaction,
                Clock.systemUTC(), new com.frostloom.market.trade.checkout.CouponSettlement(ledger),
                paymentChannel.getIfAvailable(PaymentChannel::none), tradeFacts);
    }

    @Bean
    public DeadlineWorker deadlineWorker(JdbcPaymentStore store, PaymentService payments) {
        return new DeadlineWorker(store, payments, Clock.systemUTC());
    }

    /** The deadline sweep: the delayed message is a hint, this is the guarantee. */
    @Bean
    public DeadlineSweep deadlineSweep(DeadlineWorker worker) {
        return new DeadlineSweep(worker);
    }

    /**
     * Executes due fulfilment units.
     *
     * <p>Registered only when a working Billing exists: the worker's AI path
     * cannot act without it, and a worker with a permanently refusing Billing
     * would burn every sweep turning healthy units into FAILED. Physical units
     * need no Billing, but a deployment with no Billing has no AI lines to
     * serve either, so the conditional is the same one.
     *
     * <p>PHYSICAL units execute only when a real carrier is configured; until
     * then they stay READY, which is why the port here is the refusing one and
     * never the mock.
     */
    @Bean
    @org.springframework.context.annotation.Conditional(BillingControlPlaneConfigured.class)
    public FulfillmentWorker fulfillmentWorker(JdbcFulfillmentStore store, BillingPort billing,
            ObjectProvider<PhysicalShipPort> shippingPort,
            @Value("${commerce.fulfillment.lease-seconds:30}") long leaseSeconds,
            @Value("${commerce.fulfillment.backoff-seconds:30}") long backoffSeconds,
            @Value("${commerce.fulfillment.max-attempts:8}") int maxAttempts) {
        PhysicalShipPort shipments =
                shippingPort.getIfAvailable(PhysicalShipPort::unconfigured);
        FulfillmentExecutor executor =
                new FulfillmentExecutor(store, billing, shipments);
        return new FulfillmentWorker(store, executor, workerId(), Duration.ofSeconds(leaseSeconds),
                Duration.ofSeconds(backoffSeconds), maxAttempts, Clock.systemUTC());
    }

    /**
     * The worker's lease identity.
     *
     * <p>Unique per process so two instances never share a claim. The host and
     * pid are enough for an operator to find the instance that held a lease.
     */
    private static String workerId() {
        String host = System.getenv().getOrDefault("HOSTNAME", "trade");
        return host + ":" + ProcessHandle.current().pid();
    }

    /** Runs the fulfilment sweep on a fixed delay; the row, not the tick, is the authority. */
    @Bean
    @org.springframework.context.annotation.Conditional(BillingControlPlaneConfigured.class)
    public FulfillmentSweep fulfillmentSweep(FulfillmentWorker worker) {
        return new FulfillmentSweep(worker);
    }

    /** The fulfilment sweep's tick. */
    public static final class FulfillmentSweep {
        private final FulfillmentWorker worker;

        FulfillmentSweep(FulfillmentWorker worker) {
            this.worker = worker;
        }

        @Scheduled(fixedDelayString = "${commerce.trade.fulfillment-sweep-ms:5000}")
        public void run() {
            worker.runOnce(100);
        }
    }

    /** Runs the deadline sweep on a fixed delay. */
    public static final class DeadlineSweep {
        private final DeadlineWorker worker;

        DeadlineSweep(DeadlineWorker worker) {
            this.worker = worker;
        }

        @Scheduled(fixedDelayString = "${commerce.trade.deadline-sweep-ms:30000}")
        public void run() {
            worker.sweep();
        }
    }
}
