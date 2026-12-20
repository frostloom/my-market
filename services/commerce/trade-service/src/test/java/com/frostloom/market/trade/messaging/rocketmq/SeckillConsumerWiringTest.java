package com.frostloom.market.trade.messaging.rocketmq;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.time.Duration;
import org.junit.jupiter.api.Test;

/**
 * The seckill consumer's switch: off unless someone says otherwise.
 *
 * <p>The old Go consumer still owns {@code mall_seckill_orders_v2}. Starting
 * Java against the same topic before the entry switch would give two
 * implementations of one command, so the default is off and only an explicit
 * true starts it. The group is pinned so that starting it can never join — and
 * therefore never reset — a frozen R4 group.
 */
class SeckillConsumerWiringTest {

    @Test
    void theSwitchDefaultsOff() {
        RocketMqProperties properties = new RocketMqProperties();
        assertFalse(properties.isSeckillConsumerEnabled(),
                "a default deployment must not consume the shared topic");
    }

    @Test
    void theGroupIsTheIndependentOneNotAFrozenR4Group() {
        RocketMqProperties properties = new RocketMqProperties();
        properties.setEndpoints("127.0.0.1:28081");
        properties.validate();

        assertEquals("trade_seckill_order_v1", properties.getSeckillGroup());
        for (String frozen : new String[] {"mall_seckill_persist_v2", "seckill-persist",
                "mall_order_worker_v1", "mall_promotion_worker_v1"}) {
            assertFalse(frozen.equals(properties.getSeckillGroup()),
                    "the Java consumer must never join " + frozen);
        }
    }

    @Test
    void aFrozenGroupIsRefusedOutright() {
        RocketMqProperties properties = new RocketMqProperties();
        properties.setEndpoints("127.0.0.1:28081");
        properties.setSeckillGroup("mall_seckill_persist_v2");

        assertThrows(IllegalArgumentException.class, properties::validate,
                "configuring a frozen group must fail loudly, not silently take its offsets");
    }

    @Test
    void theConsumerSubscribesToEverythingBecauseGoSetsNoTag() {
        // Go's publisher sets a key but never a tag, so a TAG filter would match
        // nothing and the consumer would sit silent. The adapter must subscribe
        // to everything and let the worker decide by event_type.
        String source = readSource(
                "src/main/java/com/frostloom/market/trade/messaging/rocketmq/SimpleConsumerMessageSource.java");
        assertTrue(source.contains("FilterExpression.SUB_ALL"),
                "the consumer must subscribe to all messages, not a tag Go never sets");
        assertFalse(source.contains("FilterExpressionType.TAG"),
                "a TAG filter would match nothing because Go sets no tag");
    }

    @Test
    void receiveAndReleaseUseTheConfiguredInvisibleWindow() {
        String source = readSource(
                "src/main/java/com/frostloom/market/trade/messaging/rocketmq/SimpleConsumerMessageSource.java");
        assertTrue(source.contains("receive(1, invisibleDuration)"),
                "SimpleConsumer.receive's duration argument is the invisibility window");
        assertTrue(source.contains("changeInvisibleDuration(message, invisibleDuration)"),
                "release must reset the configured window; the proxy rejects Duration.ZERO");
        assertFalse(source.contains("Duration.ZERO"),
                "a zero invisible duration is rejected by the RocketMQ proxy (40011)");
    }

    private static String readSource(String relative) {
        try {
            return java.nio.file.Files.readString(java.nio.file.Path.of(relative));
        } catch (java.io.IOException e) {
            throw new java.io.UncheckedIOException(e);
        }
    }

    @Test
    void thePollingLoopKeepsRunningAfterAFailedPoll() {
        SeckillMessageSource broken = new SeckillMessageSource() {
            @Override
            public Delivery receive() throws Exception {
                throw new IllegalStateException("broker is down");
            }

            @Override
            public void acknowledge(Delivery delivery) {
            }

            @Override
            public void release(Delivery delivery) {
            }

            @Override
            public void close() {
            }
        };
        SeckillPollingLoop loop = new SeckillPollingLoop(broken,
                new RocketMqSeckillWorker(new RocketMqEnvelopeCodec(),
                        new com.frostloom.market.trade.seckill.SeckillOrderConsumer(
                                new UnusedStore()),
                        (topic, messageId, eventId, sha, len, reason) -> {
                        },
                        "mall_seckill_orders_v2"),
                10, Duration.ofMillis(50));

        // A failed poll returns zero instead of throwing: a loop that died on
        // the first broker error would silently stop consuming a filling topic.
        assertEquals(0, loop.pollOnce());
        assertEquals(0, loop.pollOnce());
        loop.close();
    }

    /** No message is ever handled in the polling-loop test. */
    static final class UnusedStore
            implements com.frostloom.market.trade.seckill.SeckillOrderRepository {
        @Override
        public java.util.Optional<Allocation> findAllocation(long allocationId) {
            return java.util.Optional.empty();
        }

        @Override
        public java.util.Optional<Long> findOrder(String reservationId) {
            return java.util.Optional.empty();
        }

        @Override
        public java.util.Optional<Long> allocationOf(String reservationId) {
            return java.util.Optional.empty();
        }

        @Override
        public long quantityOf(String reservationId) {
            return 0;
        }

        @Override
        public long reserveAndInsert(String reservationId, long allocationId, long quantity,
                long seckillPriceCents, long ordinaryPriceCents, long promotionVersion,
                long acceptedAtMillis) {
            throw new AssertionError("no message should reach the store");
        }

        @Override
        public boolean markReleased(String reservationId, long allocationId, long quantity) {
            return false;
        }

        @Override
        public boolean isReleased(String reservationId) {
            return false;
        }

        @Override
        public long returnRemainder(long allocationId) {
            return 0;
        }
    }
}
