package com.frostloom.market.trade.messaging.rocketmq;

import java.io.IOException;
import java.util.List;
import org.apache.rocketmq.client.apis.ClientConfiguration;
import org.apache.rocketmq.client.apis.ClientException;
import org.apache.rocketmq.client.apis.ClientServiceProvider;
import org.apache.rocketmq.client.apis.consumer.FilterExpression;
import org.apache.rocketmq.client.apis.consumer.SimpleConsumer;
import org.apache.rocketmq.client.apis.message.MessageView;

/**
 * The vendor {@code SimpleConsumer}, bound to the seckill topic.
 *
 * <p>A {@code SimpleConsumer} is pull-based and acknowledges one message at a
 * time, which is what this worker needs: the acknowledge decision belongs to
 * the business outcome, not to a batch. The vendor's {@code ConsumeResult} is
 * mapped to the same decision — {@code SUCCESS} retires the message,
 * {@code FAILURE} leaves it for redelivery.
 *
 * <p>The consumer is built on first receive, not at startup. A broker outage
 * must not stop Trade from selling, and the consumer's absence only means
 * seckill commands wait in the topic — which is exactly what a durable topic is
 * for.
 *
 * <p>It subscribes to everything on the topic, not to a tag. Go's publisher
 * sets a message key but never a tag, so a TAG filter would match nothing and
 * the consumer would sit silent while the topic filled. The worker decides by
 * the envelope's {@code event_type} instead, which is what Go actually writes.
 */
public final class SimpleConsumerMessageSource implements SeckillMessageSource {

    private final String endpoints;
    private final String topic;
    private final String group;
    private final java.time.Duration awaitDuration;
    private final java.time.Duration invisibleDuration;

    private SimpleConsumer consumer;
    private MessageView inFlight;

    public SimpleConsumerMessageSource(String endpoints, String topic, String group,
            java.time.Duration awaitDuration, java.time.Duration invisibleDuration) {
        this.endpoints = endpoints;
        this.topic = topic;
        this.group = group;
        this.awaitDuration = awaitDuration;
        this.invisibleDuration = invisibleDuration;
    }

    @Override
    public synchronized Delivery receive() throws ClientException {
        if (inFlight == null) {
            // The second argument is the message's invisibility window, not the
            // long-poll wait. AwaitDuration is configured on the consumer builder.
            List<MessageView> received = consumer().receive(1, invisibleDuration);
            if (received.isEmpty()) {
                return null;
            }
            inFlight = received.get(0);
        }
        MessageView message = inFlight;
        byte[] body = new byte[message.getBody().remaining()];
        message.getBody().get(body);
        return new Delivery(message.getMessageId().toString(), body);
    }

    /**
     * Acknowledges the message in flight.
     *
     * <p>Only the message the caller just received can be acknowledged: the
     * vendor call takes the {@code MessageView}, not an id, so keeping the
     * in-flight view is what binds the business outcome to the right message.
     * Acknowledging anything else would retire a message this worker never
     * decided on.
     */
    @Override
    public synchronized void acknowledge(Delivery delivery) throws ClientException {
        MessageView message = inFlight;
        if (message == null || !message.getMessageId().toString().equals(delivery.messageId())) {
            throw new IllegalStateException("no in-flight message " + delivery.messageId());
        }
        consumer.ack(message);
        inFlight = null;
    }

    /**
     * Makes the in-flight message invisible again for the configured window so
     * it is redelivered later.
     *
     * <p>The 5.0.7 client has no explicit nack. The RocketMQ proxy rejects a
     * zero or sub-minimum invisible duration (response 40011), so releasing
     * resets the message to the configured invisible window instead.
     */
    @Override
    public synchronized void release(Delivery delivery) throws ClientException {
        MessageView message = inFlight;
        if (message == null || !message.getMessageId().toString().equals(delivery.messageId())) {
            throw new IllegalStateException("no in-flight message " + delivery.messageId());
        }
        consumer.changeInvisibleDuration(message, invisibleDuration);
        inFlight = null;
    }

    private SimpleConsumer consumer() throws ClientException {
        if (consumer == null) {
            ClientServiceProvider provider = ClientServiceProvider.loadService();
            consumer = provider.newSimpleConsumerBuilder()
                    .setClientConfiguration(ClientConfiguration.newBuilder()
                            .setEndpoints(endpoints)
                            .build())
                    .setConsumerGroup(group)
                    .setSubscriptionExpressions(java.util.Map.of(topic,
                            FilterExpression.SUB_ALL))
                    .setAwaitDuration(awaitDuration)
                    .build();
        }
        return consumer;
    }

    @Override
    public synchronized void close() throws IOException {
        if (consumer != null) {
            consumer.close();
            consumer = null;
        }
    }
}
