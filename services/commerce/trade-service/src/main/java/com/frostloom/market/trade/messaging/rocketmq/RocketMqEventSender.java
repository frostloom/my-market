package com.frostloom.market.trade.messaging.rocketmq;

import com.frostloom.market.trade.messaging.outbox.EventSender;
import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import java.util.Objects;
import java.util.function.LongSupplier;

/** Publishes durable Trade outbox events and trusts only an explicit broker receipt. */
public final class RocketMqEventSender implements EventSender, java.io.Closeable {

    /** Small seam around the vendor SDK; tests exercise our ACK semantics without a broker. */
    public interface Client extends java.io.Closeable {
        String send(String topic, String key, String tag, byte[] body);
        @Override
        void close() throws java.io.IOException;
    }

    private final Client client;
    private final String topic;
    private final RocketMqEnvelopeCodec codec;
    private final LongSupplier nowMillis;

    public RocketMqEventSender(Client client, String topic, RocketMqEnvelopeCodec codec,
            LongSupplier nowMillis) {
        this.client = Objects.requireNonNull(client, "client");
        if (topic == null || topic.isBlank()) {
            throw new IllegalArgumentException("RocketMQ task topic must not be blank");
        }
        this.topic = topic;
        this.codec = Objects.requireNonNull(codec, "codec");
        this.nowMillis = Objects.requireNonNull(nowMillis, "nowMillis");
    }

    @Override
    public void send(OutboxEvent event) throws SendUnknownException {
        byte[] body = codec.encode(event, nowMillis.getAsLong());
        try {
            String receipt = client.send(topic, event.eventId(), event.eventType(), body);
            if (receipt == null || receipt.isBlank()) {
                throw new SendUnknownException("RocketMQ returned no broker message id", null);
            }
        } catch (SendUnknownException unknown) {
            throw unknown;
        } catch (RuntimeException failure) {
            throw new SendUnknownException("RocketMQ send outcome is unknown", failure);
        }
    }

    @Override
    public void close() throws java.io.IOException {
        client.close();
    }
}
