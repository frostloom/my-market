package com.frostloom.market.trade;

import com.frostloom.market.trade.messaging.rocketmq.JdbcInboxFailureStore;
import com.frostloom.market.trade.messaging.rocketmq.RocketMqEnvelopeCodec;
import com.frostloom.market.trade.messaging.rocketmq.RocketMqProperties;
import com.frostloom.market.trade.messaging.rocketmq.RocketMqSeckillWorker;
import com.frostloom.market.trade.messaging.rocketmq.SeckillConsumerConfigured;
import com.frostloom.market.trade.messaging.rocketmq.SeckillMessageSource;
import com.frostloom.market.trade.messaging.rocketmq.SeckillPollingLoop;
import com.frostloom.market.trade.messaging.rocketmq.SimpleConsumerMessageSource;
import com.frostloom.market.trade.seckill.JdbcSeckillOrderStore;
import com.frostloom.market.trade.seckill.SeckillOrderConsumer;
import javax.sql.DataSource;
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
                properties.getAwaitDuration());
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
    public SeckillOrderConsumer seckillOrderConsumer(JdbcSeckillOrderStore store) {
        return new SeckillOrderConsumer(store);
    }
}
