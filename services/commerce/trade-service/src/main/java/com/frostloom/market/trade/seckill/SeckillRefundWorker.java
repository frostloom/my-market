package com.frostloom.market.trade.seckill;

import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.util.List;

/** Executes due refund intents behind a lease. */
public final class SeckillRefundWorker {

    private final SeckillRefundRepository refunds;
    private final SeckillRefundChannel channel;
    private final String workerId;
    private final Duration lease;
    private final Duration baseBackoff;
    private final int maxAttempts;
    private final Clock clock;

    public SeckillRefundWorker(SeckillRefundRepository refunds, SeckillRefundChannel channel,
            String workerId, Duration lease, Duration baseBackoff, int maxAttempts, Clock clock) {
        this.refunds = refunds;
        this.channel = channel;
        this.workerId = workerId;
        this.lease = lease;
        this.baseBackoff = baseBackoff;
        this.maxAttempts = maxAttempts;
        this.clock = clock;
    }

    public int runOnce(int limit) {
        List<SeckillRefundTask> due = refunds.due(clock.instant(), limit);
        int attempted = 0;
        for (SeckillRefundTask task : due) {
            Instant now = clock.instant();
            if (!refunds.claim(task.refundId(), workerId, now, now.plus(lease))) {
                continue;
            }
            attempted++;
            long refunded;
            try {
                refunded = channel.refund(task);
                if (refunded != task.amountCents()) {
                    throw new SeckillRefundRefusedException(
                            "provider refunded " + refunded + " of " + task.amountCents());
                }
            } catch (SeckillRefundRefusedException refused) {
                refunds.fail(task, workerId, refused.getMessage(), clock.instant());
                continue;
            } catch (RuntimeException unknown) {
                int attempts = task.attempts() + 1;
                if (attempts >= maxAttempts) {
                    refunds.fail(task, workerId, unknown.getMessage(), clock.instant());
                } else {
                    long multiplier = Math.min(1L << Math.min(attempts - 1, 6), 64L);
                    refunds.reschedule(task, workerId, unknown.getMessage(), clock.instant(),
                            clock.instant().plus(baseBackoff.multipliedBy(multiplier)));
                }
                continue;
            }
            // Completion is a terminal write. If it fails, keep the lease and let
            // it expire rather than rewriting a successful channel result as UNKNOWN.
            refunds.complete(task.refundId(), workerId, clock.instant());
        }
        return attempted;
    }
}
