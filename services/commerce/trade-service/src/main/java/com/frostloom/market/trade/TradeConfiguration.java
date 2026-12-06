package com.frostloom.market.trade;

import com.frostloom.market.trade.fulfillment.FulfillmentScheduler;
import com.frostloom.market.trade.fulfillment.JdbcFulfillmentStore;
import com.frostloom.market.trade.payment.DeadlineWorker;
import com.frostloom.market.trade.payment.JdbcPaymentStore;
import com.frostloom.market.trade.payment.PaymentService;
import java.time.Clock;
import javax.sql.DataSource;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.scheduling.annotation.EnableScheduling;
import org.springframework.scheduling.annotation.Scheduled;

/**
 * Wires payment and the deadline sweep into the trade context.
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
 * ever arrived.
 *
 * <p>The outbox relay is deliberately not registered here. A relay needs a
 * broker sender, and a sender that is not attached must not be simulated: an
 * always-failing sender would make the sweep spin, and a permissive one would
 * mark rows SENT that no broker ever saw. Until the RocketMQ producer is
 * wired, rows stay PENDING, which is the honest state.
 */
@Configuration
@EnableScheduling
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class TradeConfiguration {

    @Bean
    public DataSource dataSource(
            @Value("${spring.datasource.url}") String url,
            @Value("${spring.datasource.username:}") String username,
            @Value("${spring.datasource.password:}") String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    @Bean
    public JdbcPaymentStore paymentStore(DataSource dataSource) {
        return new JdbcPaymentStore(dataSource);
    }

    @Bean
    public JdbcFulfillmentStore fulfillmentStore(DataSource dataSource) {
        return new JdbcFulfillmentStore(dataSource);
    }

    @Bean
    public FulfillmentScheduler fulfillmentScheduler(DataSource dataSource, JdbcFulfillmentStore store) {
        return new FulfillmentScheduler(dataSource, store);
    }

    @Bean
    public PaymentService paymentService(JdbcPaymentStore store, FulfillmentScheduler scheduler) {
        // Scheduling runs inside the settlement's transaction: a paid checkout
        // and its tasks commit together or not at all.
        store.setFulfillmentScheduler(scheduler::schedulePaidCheckout);
        return new PaymentService(store, store, store, store, store::inTransaction, Clock.systemUTC());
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
