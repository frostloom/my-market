package com.frostloom.market.trade.messaging.rocketmq;

import java.time.Duration;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.TimeUnit;

/**
 * Polls the seckill topic on its own thread.
 *
 * <p>It is a plain thread rather than an {@code @Scheduled} method because a
 * long poll would otherwise occupy the scheduler that also runs the outbox
 * relay and the fulfilment sweep. Its own thread means a slow or absent broker
 * delays only seckill commands.
 *
 * <p>The loop never lets an exception escape: a broker or database failure is
 * logged by the fact that the loop keeps running, and the unacknowledged
 * message is redelivered. A loop that died on the first error would silently
 * stop consuming a topic that is still filling up.
 */
public final class SeckillPollingLoop implements AutoCloseable {

    private static final System.Logger LOG = System.getLogger(SeckillPollingLoop.class.getName());

    private final SeckillMessageSource source;
    private final RocketMqSeckillWorker worker;
    private final int batch;
    private final Duration idlePause;
    private final ScheduledExecutorService executor;

    public SeckillPollingLoop(SeckillMessageSource source, RocketMqSeckillWorker worker,
            int batch, Duration idlePause) {
        this.source = source;
        this.worker = worker;
        this.batch = batch;
        this.idlePause = idlePause;
        this.executor = Executors.newSingleThreadScheduledExecutor(runnable -> {
            Thread thread = new Thread(runnable, "trade-seckill-consumer");
            thread.setDaemon(true);
            return thread;
        });
    }

    /** Starts polling; the first poll runs after one idle pause. */
    public void start() {
        executor.scheduleWithFixedDelay(this::pollOnce, 0, idlePause.toMillis(),
                TimeUnit.MILLISECONDS);
    }

    /** One poll; visible so a test can drive it without the scheduler. */
    public int pollOnce() {
        try {
            return worker.drain(source, batch);
        } catch (Exception failure) {
            // The message was not acknowledged, so the broker will redeliver it.
            // Keep the loop alive, but say so: a consumer that stops creating
            // orders must be distinguishable from an empty topic.
            LOG.log(System.Logger.Level.WARNING,
                    "seckill poll failed; the message stays for redelivery", failure);
            return 0;
        }
    }

    @Override
    public void close() {
        executor.shutdownNow();
        try {
            source.close();
        } catch (java.io.IOException ignored) {
            // Closing is best-effort; the process is going away.
        }
    }
}
