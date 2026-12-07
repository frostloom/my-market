package com.frostloom.market.trade.messaging.rocketmq;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;

import org.junit.jupiter.api.Test;

/** Pins the runtime resource names without touching the frozen R4 groups. */
class RocketMqPropertiesTest {

    @Test
    void defaultsKeepTheSeckillConsumerDarkAndUseAnIndependentGroup() {
        RocketMqProperties properties = new RocketMqProperties();

        assertEquals("commerce_trade_tasks_v1", properties.getTaskTopic());
        assertEquals("mall_seckill_orders_v2", properties.getSeckillTopic());
        assertEquals("trade_seckill_order_v1", properties.getSeckillGroup());
        assertFalse(properties.isSeckillConsumerEnabled());
        assertEquals(100, properties.getBatchSize());
    }

    @Test
    void aFrozenR4ConsumerGroupIsNeverAcceptedForJavaTrade() {
        RocketMqProperties properties = new RocketMqProperties();
        properties.setSeckillGroup("mall_seckill_persist_v2");

        assertThrows(IllegalArgumentException.class, properties::validate);
    }
}
