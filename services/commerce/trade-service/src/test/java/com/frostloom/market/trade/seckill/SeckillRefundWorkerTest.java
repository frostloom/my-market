package com.frostloom.market.trade.seckill;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/** The channel outcome decides complete, retry, or terminal failure. */
class SeckillRefundWorkerTest {

    private static final Instant NOW = Instant.parse("2026-12-12T06:00:00Z");

    @Test
    void aConfirmedChannelRefundCompletesTheUnit() {
        FakeRefunds refunds = new FakeRefunds(task());
        SeckillRefundWorker worker = worker(refunds, task -> task.amountCents());

        assertEquals(1, worker.runOnce(10));

        assertEquals(List.of(41L), refunds.completed);
        assertTrue(refunds.rescheduled.isEmpty());
        assertTrue(refunds.failed.isEmpty());
    }

    @Test
    void anUnknownChannelOutcomeIsRescheduledWithTheSameReference() {
        SeckillRefundTask task = task();
        FakeRefunds refunds = new FakeRefunds(task);
        SeckillRefundWorker worker = worker(refunds, ignored -> {
            throw new IllegalStateException("timeout after request");
        });

        worker.runOnce(10);

        assertTrue(refunds.completed.isEmpty());
        assertEquals(1, refunds.rescheduled.size());
        assertEquals(task.refundRef(), refunds.rescheduled.get(0).refundRef());
        assertEquals(1, refunds.rescheduled.get(0).attempts());
        assertEquals(NOW.plusSeconds(5), refunds.rescheduled.get(0).nextRunAt());
    }

    @Test
    void aDefiniteChannelRefusalStopsRetrying() {
        FakeRefunds refunds = new FakeRefunds(task());
        SeckillRefundWorker worker = worker(refunds, ignored -> {
            throw new SeckillRefundRefusedException("provider rejected the refund");
        });

        worker.runOnce(10);

        assertTrue(refunds.completed.isEmpty());
        assertEquals(1, refunds.failed.size());
        assertEquals(1, refunds.failed.get(0).attempts());
    }

    private static SeckillRefundWorker worker(FakeRefunds refunds, SeckillRefundChannel channel) {
        return new SeckillRefundWorker(refunds, channel, "refund-worker", Duration.ofSeconds(30),
                Duration.ofSeconds(5), 3, Clock.fixed(NOW, ZoneOffset.UTC));
    }

    private static SeckillRefundTask task() {
        return new SeckillRefundTask(41L, 77L, "S20261212060000000001", 501L, 6001L, 1L,
                1990L, "seckill-refund:77", "REQUESTED", 0, NOW);
    }

    private record Rescheduled(SeckillRefundTask task, String refundRef, int attempts,
            Instant nextRunAt) {
    }

    private record Failed(SeckillRefundTask task, int attempts) {
    }

    private static final class FakeRefunds implements SeckillRefundRepository {
        private final List<SeckillRefundTask> due;
        final List<Long> completed = new ArrayList<>();
        final List<Rescheduled> rescheduled = new ArrayList<>();
        final List<Failed> failed = new ArrayList<>();

        FakeRefunds(SeckillRefundTask... due) {
            this.due = List.of(due);
        }

        @Override
        public List<SeckillRefundTask> due(Instant now, int limit) {
            return due.stream().filter(task -> !task.nextRunAt().isAfter(now)).limit(limit).toList();
        }

        @Override
        public boolean claim(long refundId, String worker, Instant now, Instant leaseUntil) {
            return true;
        }

        @Override
        public void complete(long refundId, String worker, Instant now) {
            completed.add(refundId);
        }

        @Override
        public void reschedule(SeckillRefundTask task, String worker, String reason, Instant now,
                Instant nextRunAt) {
            rescheduled.add(new Rescheduled(task, task.refundRef(), task.attempts() + 1, nextRunAt));
        }

        @Override
        public void fail(SeckillRefundTask task, String worker, String reason, Instant now) {
            failed.add(new Failed(task, task.attempts() + 1));
        }

        @Override
        public Optional<SeckillRefundTask> find(long refundId) {
            return due.stream().filter(task -> task.refundId() == refundId).findFirst();
        }
    }
}
