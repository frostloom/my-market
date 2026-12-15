package com.frostloom.market.trade.messaging.rocketmq;

import java.io.IOException;
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.LongSupplier;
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

    /** How long a failed producer build pauses further SDK builds. */
    static final long DEFAULT_BUILD_BACKOFF_MS = 5_000;

    /** Small seam so tests can exercise build failures without a broker. */
    interface ProducerFactory {
        Producer create(String endpoints, String topic) throws ClientException;
    }

    private final String endpoints;
    private final String topic;
    private final ProducerFactory producerFactory;
    private final LongSupplier nowMillis;
    private final long buildBackoffMillis;
    private final AtomicReference<Producer> producer = new AtomicReference<>();
    private final AtomicReference<ClientServiceProvider> provider = new AtomicReference<>();
    private volatile String lastFailure;
    private volatile long nextBuildAtMillis;

    public LazyRocketMqClient(String endpoints, String topic) {
        this(endpoints, topic, LazyRocketMqClient::buildProducer, System::currentTimeMillis,
                DEFAULT_BUILD_BACKOFF_MS);
    }

    LazyRocketMqClient(String endpoints, String topic, ProducerFactory producerFactory,
            LongSupplier nowMillis, long buildBackoffMillis) {
        if (endpoints == null || endpoints.isBlank() || topic == null || topic.isBlank()) {
            throw new IllegalArgumentException("RocketMQ endpoints and topic must not be blank");
        }
        this.endpoints = endpoints;
        this.topic = topic;
        this.producerFactory = producerFactory;
        this.nowMillis = nowMillis;
        this.buildBackoffMillis = buildBackoffMillis;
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
            lastFailure = message(failure);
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
            if (current != null) {
                return current;
            }
            long now = nowMillis.getAsLong();
            if (now < nextBuildAtMillis) {
                throw new ClientException(lastFailure);
            }
            try {
                current = producerFactory.create(endpoints, topic);
                producer.set(current);
                nextBuildAtMillis = 0;
                return current;
            } catch (ClientException | RuntimeException failure) {
                nextBuildAtMillis = now + buildBackoffMillis;
                lastFailure = message(failure);
                throw failure;
            }
        }
    }

    private static String message(Exception failure) {
        return failure.getMessage() == null ? failure.getClass().getName() : failure.getMessage();
    }

    private static Producer buildProducer(String endpoints, String topic) throws ClientException {
        return ClientServiceProvider.loadService().newProducerBuilder()
                .setClientConfiguration(ClientConfiguration.newBuilder()
                        .setEndpoints(endpoints)
                        .build())
                .setTopics(topic)
                .build();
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
