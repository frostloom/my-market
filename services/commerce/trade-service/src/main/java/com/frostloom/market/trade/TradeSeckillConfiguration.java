package com.frostloom.market.trade;

import com.frostloom.market.trade.messaging.rocketmq.JdbcInboxFailureStore;
import com.frostloom.market.trade.messaging.rocketmq.RocketMqEnvelopeCodec;
import com.frostloom.market.trade.messaging.rocketmq.RocketMqProperties;
import com.frostloom.market.trade.messaging.rocketmq.RocketMqSeckillWorker;
import com.frostloom.market.trade.messaging.rocketmq.SeckillConsumerConfigured;
import com.frostloom.market.trade.messaging.rocketmq.SeckillMessageSource;
import com.frostloom.market.trade.messaging.rocketmq.SeckillPollingLoop;
import com.frostloom.market.trade.messaging.rocketmq.SimpleConsumerMessageSource;
import com.frostloom.market.trade.seckill.JdbcSeckillAllocationCatalog;
import com.frostloom.market.trade.seckill.JdbcSeckillOrderStore;
import com.frostloom.market.trade.seckill.JdbcSeckillRefundStore;
import com.frostloom.market.trade.seckill.SeckillOrderConsumer;
import com.frostloom.market.trade.seckill.SeckillPaymentService;
import com.frostloom.market.trade.seckill.SeckillRefundChannel;
import com.frostloom.market.trade.seckill.SeckillRefundWorker;
import com.frostloom.market.trade.seckill.TradeSeckillGrpcServer;
import com.frostloom.market.trade.seckill.TradeSeckillGrpcService;
import java.time.Clock;
import java.time.Duration;
import javax.sql.DataSource;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Wires the dark-launched seckill command consumer.
 *
 * <p>It is a configuration of its own, not part of {@link TradeConfiguration},
 * because it is the one piece of the runtime that is off by default and owns a
 * frozen topic. Keeping it separate makes that boundary visible: this class is
 * the only place Java subscribes to {@code mall_seckill_orders_v2}, and it is
 * registered only when the entry switch is explicitly flipped.
 *
 * <p>Its group is fixed to {@code trade_seckill_order_v1}. It never subscribes
 * as a frozen R4 group, so starting it cannot steal the old consumer's messages
 * or reset its offsets.
 */
@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class TradeSeckillConfiguration {

    /**
     * The consumer loop, registered only when the endpoint is configured
     * <em>and</em> {@code rocketmq.seckill-consumer-enabled} is explicitly true.
     *
     * <p>The default is false because the entry switch is not this release's to
     * flip: the old consumer still owns the topic, and Java must not take its
     * share of the traffic until that is decided.
     */
    @Bean(destroyMethod = "close")
    @org.springframework.context.annotation.Conditional(SeckillConsumerConfigured.class)
    public SeckillPollingLoop seckillPollingLoop(RocketMqProperties properties,
            SeckillOrderConsumer orders, JdbcInboxFailureStore failures) {
        properties.validate();
        SeckillMessageSource source = new SimpleConsumerMessageSource(properties.getEndpoints(),
                properties.getSeckillTopic(), properties.getSeckillGroup(),
                properties.getAwaitDuration(), properties.getInvisibleDuration());
        RocketMqSeckillWorker worker = new RocketMqSeckillWorker(new RocketMqEnvelopeCodec(),
                orders, failures, properties.getSeckillTopic());
        SeckillPollingLoop loop = new SeckillPollingLoop(source, worker,
                properties.getBatchSize(), properties.getAwaitDuration());
        loop.start();
        return loop;
    }

    @Bean
    public JdbcInboxFailureStore inboxFailureStore(DataSource dataSource) {
        return new JdbcInboxFailureStore(dataSource);
    }

    @Bean
    public JdbcSeckillOrderStore seckillOrderStore(DataSource dataSource) {
        return new JdbcSeckillOrderStore(dataSource);
    }

    @Bean
    public JdbcSeckillAllocationCatalog seckillAllocationCatalog(DataSource dataSource) {
        return new JdbcSeckillAllocationCatalog(dataSource);
    }

    @Bean
    public SeckillOrderConsumer seckillOrderConsumer(JdbcSeckillOrderStore store,
            JdbcSeckillAllocationCatalog allocations) {
        return new SeckillOrderConsumer(store, allocations);
    }

    @Bean
    public SeckillPaymentService seckillPaymentService(JdbcSeckillOrderStore store) {
        return new SeckillPaymentService(store, Clock.systemUTC());
    }

    @Bean
    public JdbcSeckillRefundStore seckillRefundStore(DataSource dataSource) {
        return new JdbcSeckillRefundStore(dataSource);
    }

    /**
     * Refund execution is dark until a real channel adapter exists. Enabling the
     * switch without an adapter fails at startup rather than pretending a refund.
     */
    @Bean
    @ConditionalOnProperty(prefix = "commerce.seckill.refund-execution",
            name = "enabled", havingValue = "true")
    public SeckillRefundWorker seckillRefundWorker(JdbcSeckillRefundStore refunds,
            SeckillRefundChannel channel,
            @Value("${commerce.seckill.refund-execution.lease-seconds:30}") long leaseSeconds,
            @Value("${commerce.seckill.refund-execution.backoff-seconds:30}") long backoffSeconds,
            @Value("${commerce.seckill.refund-execution.max-attempts:8}") int maxAttempts) {
        String worker = System.getenv().getOrDefault("HOSTNAME", "trade")
                + ":" + ProcessHandle.current().pid();
        return new SeckillRefundWorker(refunds, channel, worker,
                Duration.ofSeconds(leaseSeconds), Duration.ofSeconds(backoffSeconds),
                maxAttempts, Clock.systemUTC());
    }

    @Bean
    @ConditionalOnProperty(prefix = "commerce.seckill.refund-execution",
            name = "enabled", havingValue = "true")
    public SeckillRefundSweep seckillRefundSweep(SeckillRefundWorker worker) {
        return new SeckillRefundSweep(worker);
    }

    public static final class SeckillRefundSweep {
        private final SeckillRefundWorker worker;

        SeckillRefundSweep(SeckillRefundWorker worker) {
            this.worker = worker;
        }

        @org.springframework.scheduling.annotation.Scheduled(
                fixedDelayString = "${commerce.seckill.refund-execution.sweep-ms:5000}")
        public void run() {
            worker.runOnce(100);
        }
    }

    @Bean
    public TradeSeckillGrpcService tradeSeckillGrpcService(SeckillOrderConsumer orders,
            JdbcSeckillOrderStore allocations, SeckillPaymentService payments) {
        return new TradeSeckillGrpcService(orders, allocations, payments, Clock.systemUTC());
    }

    /**
     * Starts the Go-facing authority endpoint only when its port is configured.
     * Tests and HTTP-only deployments therefore do not contend for a listener.
     */
    @Bean(destroyMethod = "close")
    @ConditionalOnProperty(prefix = "commerce.trade", name = "grpc-port")
    public TradeSeckillGrpcServer tradeSeckillGrpcServer(
            TradeSeckillGrpcService service,
            @Value("${commerce.trade.grpc-port}") int port,
            @Value("${commerce.trade.grpc-control-token:}") String token) {
        return TradeSeckillGrpcServer.start(port, service, token);
    }

    /**
     * The operator's seckill reads.
     *
     * <p>Needs only Trade's own datasource: every row is in the trade schema.
     */
    @Bean
    public com.frostloom.market.trade.seckill.JdbcSeckillOperations seckillOperations(
            DataSource dataSource) {
        return new com.frostloom.market.trade.seckill.JdbcSeckillOperations(dataSource);
    }

    /**
     * The seckill view's service, and its one audited command.
     *
     * <p>Conditional on the ledger connection because a campaign close writes a
     * {@code governance_audit} row: moving stock between ledgers must leave a
     * record of who asked, and a service that could close without one would be
     * an unexplained movement.
     */
    @Bean
    @org.springframework.context.annotation.Conditional(
            com.frostloom.market.trade.CouponLedgerConfigured.class)
    public com.frostloom.market.trade.seckill.SeckillOperationsService seckillOperationsService(
            com.frostloom.market.trade.seckill.JdbcSeckillOperations operations,
            JdbcSeckillOrderStore allocations, SeckillOrderConsumer orders,
            com.frostloom.market.governance.JdbcReportStore governanceAudit) {
        return new com.frostloom.market.trade.seckill.SeckillOperationsService(operations,
                allocations, orders, governanceAudit, java.time.Clock.systemUTC());
    }
}
