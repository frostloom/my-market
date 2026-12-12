package com.frostloom.market.trade.seckill;

import java.time.Instant;
import java.util.List;
import java.util.Optional;

/** Persistence and lease boundary for seckill refund execution. */
public interface SeckillRefundRepository {

    List<SeckillRefundTask> due(Instant now, int limit);

    boolean claim(long refundId, String worker, Instant now, Instant leaseUntil);

    void complete(long refundId, String worker, Instant now);

    void reschedule(SeckillRefundTask task, String worker, String reason, Instant now,
            Instant nextRunAt);

    void fail(SeckillRefundTask task, String worker, String reason, Instant now);

    Optional<SeckillRefundTask> find(long refundId);
}
