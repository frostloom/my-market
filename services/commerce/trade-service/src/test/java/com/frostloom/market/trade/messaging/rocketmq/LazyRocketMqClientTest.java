package com.frostloom.market.trade.messaging.rocketmq;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicLong;
import org.apache.rocketmq.client.apis.ClientException;
import org.junit.jupiter.api.Test;

/**
 * The lazy RocketMQ client backs off after a failed producer build.
 *
 * <p>Fails if an unreachable broker makes every outbox event build a new SDK
 * producer: a failed sweep retries each pending row, so without a pause a
 * broker outage leaks resources and can OOM the service the outbox exists to
 * protect.
 */
class LazyRocketMqClientTest {

    @Test
    void aFailedProducerBuildIsPausedBeforeTheNextAttempt() {
        AtomicInteger builds = new AtomicInteger();
        AtomicLong now = new AtomicLong(1_000);
        LazyRocketMqClient client = new LazyRocketMqClient("broker:8081", "topic",
                (endpoints, topic) -> {
                    builds.incrementAndGet();
                    throw new ClientException("broker unreachable");
                },
                now::get, 5_000);

        for (int attempt = 0; attempt < 3; attempt++) {
            RuntimeException failure = assertThrows(RuntimeException.class,
                    () -> client.send("topic", "key", "tag", new byte[0]));
            assertTrue(failure.getCause() instanceof ClientException);
        }
        assertEquals(1, builds.get(), "all sends during the backoff reuse one failure");
        assertEquals("broker unreachable", client.lastFailure());

        now.addAndGet(4_999);
        assertThrows(RuntimeException.class,
                () -> client.send("topic", "key", "tag", new byte[0]));
        assertEquals(1, builds.get(), "the backoff is still open");

        now.addAndGet(1);
        assertThrows(RuntimeException.class,
                () -> client.send("topic", "key", "tag", new byte[0]));
        assertEquals(2, builds.get(), "one new build is allowed after the backoff");
    }
}
