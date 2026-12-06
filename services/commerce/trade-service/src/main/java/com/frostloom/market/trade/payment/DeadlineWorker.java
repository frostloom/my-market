package com.frostloom.market.trade.payment;

import java.time.Clock;
import java.time.Instant;
import java.util.List;

/**
 * The deadline sweep.
 *
 * <p>Delayed messages are a convenience, not a guarantee: a broker restart, a
 * lost message or a worker that died between receiving the wake-up and acting
 * all leave a deadline that nobody processed. This sweep is what makes the
 * deadline durable — it reads the rows, and the rows are the authority.
 */
public final class DeadlineWorker {

    private final DeadlineTaskRepository deadlines;
    private final PaymentService payments;
    private final Clock clock;

    public DeadlineWorker(DeadlineTaskRepository deadlines, PaymentService payments, Clock clock) {
        this.deadlines = deadlines;
        this.payments = payments;
        this.clock = clock;
    }

    /**
     * Processes every pending task whose due time has passed.
     *
     * <p>A task that keeps failing is isolated rather than re-thrown, so one
     * poison row cannot stop the rest of the sweep. The failure is recorded on
     * the row by {@link PaymentService#processDeadline}, which is what a human
     * reads later.
     */
    public int sweep() {
        Instant now = clock.instant();
        int processed = 0;
        List<DeadlineTaskRepository.Task> due = deadlines.dueBefore(now);
        for (DeadlineTaskRepository.Task task : due) {
            try {
                payments.processDeadline(task.taskId(), task.generation());
                processed++;
            } catch (RuntimeException failure) {
                // A poison task is recorded on its own row by the service; the
                // sweep must still process the tasks behind it.
            }
        }
        return processed;
    }
}
