package com.frostloom.market.trade.messaging.rocketmq;

import static org.junit.jupiter.api.Assertions.assertArrayEquals;
import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.trade.messaging.outbox.EventSender;
import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import java.util.ArrayList;
import java.util.List;
import org.junit.jupiter.api.Test;

/** The transport adapter must never confuse an attempted send with an ACK. */
class RocketMqEventSenderTest {

    @Test
    void anAcknowledgedSendCarriesTheStableIdentity() throws Exception {
        CapturingClient client = new CapturingClient();
        RocketMqEventSender sender = new RocketMqEventSender(client, "commerce_trade_tasks_v1",
                new RocketMqEnvelopeCodec(), () -> 1795771200000L);
        OutboxEvent event = event();

        sender.send(event);

        assertEquals("commerce_trade_tasks_v1", client.topic);
        assertEquals("event-1", client.key);
        assertEquals("FULFILLMENT_DUE", client.tag);
        assertArrayEquals(new RocketMqEnvelopeCodec().encode(event, 1795771200000L), client.body);
    }

    @Test
    void anEmptyReceiptIsAnUnknownOutcome() {
        CapturingClient client = new CapturingClient();
        client.receipt = "";
        RocketMqEventSender sender = new RocketMqEventSender(client, "commerce_trade_tasks_v1",
                new RocketMqEnvelopeCodec(), () -> 1795771200000L);

        assertThrows(EventSender.SendUnknownException.class, () -> sender.send(event()));
    }

    @Test
    void aTransportFailureIsAnUnknownOutcome() {
        CapturingClient client = new CapturingClient();
        client.failure = new IllegalStateException("timeout after send");
        RocketMqEventSender sender = new RocketMqEventSender(client, "commerce_trade_tasks_v1",
                new RocketMqEnvelopeCodec(), () -> 1795771200000L);

        assertThrows(EventSender.SendUnknownException.class, () -> sender.send(event()));
    }

    @Test
    void closeReleasesTheTransportClient() throws Exception {
        CapturingClient client = new CapturingClient();
        RocketMqEventSender sender = new RocketMqEventSender(client, "commerce_trade_tasks_v1",
                new RocketMqEnvelopeCodec(), () -> 1795771200000L);

        sender.close();

        assertEquals(1, client.closes);
    }

    private static OutboxEvent event() {
        return new OutboxEvent("event-1", "FULFILLMENT_DUE", 42L,
                "{\"tradeId\":42}", "PENDING");
    }

    static final class CapturingClient implements RocketMqEventSender.Client {
        String topic;
        String key;
        String tag;
        byte[] body;
        String receipt = "broker-id";
        RuntimeException failure;
        int closes;

        @Override
        public String send(String newTopic, String newKey, String newTag, byte[] newBody) {
            topic = newTopic;
            key = newKey;
            tag = newTag;
            body = newBody;
            if (failure != null) {
                throw failure;
            }
            return receipt;
        }

        @Override
        public void close() {
            closes++;
        }
    }
}
