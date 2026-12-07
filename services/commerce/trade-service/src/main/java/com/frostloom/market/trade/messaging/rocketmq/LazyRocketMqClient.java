package com.frostloom.market.trade.messaging.rocketmq;

import java.io.IOException;
import java.util.concurrent.atomic.AtomicReference;
import org.apache.rocketmq.client.apis.ClientConfiguration;
import org.apache.rocketmq.client.apis.ClientException;
import org.apache.rocketmq.client.apis.ClientServiceProvider;
import org.apache.rocketmq.client.apis.message.Message;
import org.apache.rocketmq.client.apis.producer.Producer;
import org.apache.rocketmq.client.apis.producer.SendReceipt;

/**
 * Creates the vendor producer on first use, not at startup.
 *
 * <p>A broker outage must not stop Trade from accepting orders: the outbox row
 * is the durable intent, and it is delivered when the broker returns. Building
 * the client eagerly would turn a transient broker problem into a crash-looping
 * service that also cannot sell, so the connection is deferred and the health
 * signal reports what the last delivery actually did.
 */
public final class LazyRocketMqClient implements RocketMqEventSender.Client,
        OutboxDeliveryHealth.DeliveryStatus {

    private final String endpoints;
    private final String topic;
    private final AtomicReference<Producer> producer = new AtomicReference<>();
    private final AtomicReference<ClientServiceProvider> provider = new AtomicReference<>();
    private volatile String lastFailure;

    public LazyRocketMqClient(String endpoints, String topic) {
        if (endpoints == null || endpoints.isBlank() || topic == null || topic.isBlank()) {
            throw new IllegalArgumentException("RocketMQ endpoints and topic must not be blank");
        }
        this.endpoints = endpoints;
        this.topic = topic;
    }

    @Override
    public String send(String ignoredTopic, String key, String tag, byte[] body) {
        try {
            Producer current = producer();
            Message message = provider().newMessageBuilder()
                    .setTopic(topic)
                    .setTag(tag)
                    .setKeys(key)
                    .setBody(body)
                    .build();
            SendReceipt receipt = current.send(message);
            lastFailure = null;
            return receipt == null || receipt.getMessageId() == null
                    ? null
                    : receipt.getMessageId().toString();
        } catch (ClientException | RuntimeException failure) {
            lastFailure = failure.getMessage();
            // The SDK cannot tell "never sent" from "sent, response lost".
            throw new IllegalStateException("RocketMQ send outcome is unknown", failure);
        }
    }

    /** Why the last delivery failed, or null when the last one was acknowledged. */
    @Override
    public String lastFailure() {
        return lastFailure;
    }

    private Producer producer() throws ClientException {
        Producer current = producer.get();
        if (current != null) {
            return current;
        }
        synchronized (this) {
            current = producer.get();
            if (current == null) {
                current = provider().newProducerBuilder()
                        .setClientConfiguration(ClientConfiguration.newBuilder()
                                .setEndpoints(endpoints)
                                .build())
                        .setTopics(topic)
                        .build();
                producer.set(current);
            }
            return current;
        }
    }

    private ClientServiceProvider provider() {
        ClientServiceProvider current = provider.get();
        if (current == null) {
            current = ClientServiceProvider.loadService();
            provider.compareAndSet(null, current);
            current = provider.get();
        }
        return current;
    }

    @Override
    public void close() throws IOException {
        Producer current = producer.getAndSet(null);
        if (current != null) {
            current.close();
        }
    }
}
