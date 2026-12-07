package com.frostloom.market.trade.messaging.rocketmq;

import java.time.Duration;
import java.util.Set;
import org.springframework.boot.context.properties.ConfigurationProperties;

/** Runtime RocketMQ client settings; endpoints always name the 5.x gRPC proxy. */
@ConfigurationProperties(prefix = "rocketmq")
public class RocketMqProperties {

    private static final Set<String> FROZEN_GROUPS = Set.of(
            "mall_order_worker_v1", "mall_order_worker_v1_mall_order_work_v1",
            "mall_promotion_worker_v1", "mall_seckill_persist_v2", "seckill-persist");

    private String endpoints = "";
    private String taskTopic = "commerce_trade_tasks_v1";
    private String taskGroup = "trade_fulfillment_worker_v1";
    private String seckillTopic = "mall_seckill_orders_v2";
    private String seckillGroup = "trade_seckill_order_v1";
    private boolean seckillConsumerEnabled;
    private int batchSize = 100;
    private Duration requestTimeout = Duration.ofSeconds(5);
    private Duration awaitDuration = Duration.ofSeconds(5);
    private Duration invisibleDuration = Duration.ofSeconds(30);

    public void validate() {
        requireName(taskTopic, "task topic");
        requireName(taskGroup, "task group");
        requireName(seckillTopic, "seckill topic");
        requireName(seckillGroup, "seckill group");
        if (FROZEN_GROUPS.contains(taskGroup) || FROZEN_GROUPS.contains(seckillGroup)) {
            throw new IllegalArgumentException("Java Trade must not reuse a frozen R4 consumer group");
        }
        if (batchSize <= 0 || batchSize > 1024) {
            throw new IllegalArgumentException("RocketMQ batch size must be within 1..1024");
        }
        requirePositive(requestTimeout, "request timeout");
        requirePositive(awaitDuration, "await duration");
        requirePositive(invisibleDuration, "invisible duration");
    }

    private static void requireName(String value, String label) {
        if (value == null || value.isBlank()) {
            throw new IllegalArgumentException(label + " must not be blank");
        }
    }

    private static void requirePositive(Duration value, String label) {
        if (value == null || value.isZero() || value.isNegative()) {
            throw new IllegalArgumentException(label + " must be positive");
        }
    }

    public String getEndpoints() { return endpoints; }
    public void setEndpoints(String endpoints) { this.endpoints = endpoints; }
    public String getTaskTopic() { return taskTopic; }
    public void setTaskTopic(String taskTopic) { this.taskTopic = taskTopic; }
    public String getTaskGroup() { return taskGroup; }
    public void setTaskGroup(String taskGroup) { this.taskGroup = taskGroup; }
    public String getSeckillTopic() { return seckillTopic; }
    public void setSeckillTopic(String seckillTopic) { this.seckillTopic = seckillTopic; }
    public String getSeckillGroup() { return seckillGroup; }
    public void setSeckillGroup(String seckillGroup) { this.seckillGroup = seckillGroup; }
    public boolean isSeckillConsumerEnabled() { return seckillConsumerEnabled; }
    public void setSeckillConsumerEnabled(boolean enabled) { this.seckillConsumerEnabled = enabled; }
    public int getBatchSize() { return batchSize; }
    public void setBatchSize(int batchSize) { this.batchSize = batchSize; }
    public Duration getRequestTimeout() { return requestTimeout; }
    public void setRequestTimeout(Duration requestTimeout) { this.requestTimeout = requestTimeout; }
    public Duration getAwaitDuration() { return awaitDuration; }
    public void setAwaitDuration(Duration awaitDuration) { this.awaitDuration = awaitDuration; }
    public Duration getInvisibleDuration() { return invisibleDuration; }
    public void setInvisibleDuration(Duration invisibleDuration) { this.invisibleDuration = invisibleDuration; }
}
