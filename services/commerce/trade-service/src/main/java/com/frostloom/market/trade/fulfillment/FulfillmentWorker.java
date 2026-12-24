package com.frostloom.market.trade.fulfillment;

import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.util.List;

/**
 * Executes due fulfilment units, one lease at a time.
 *
 * <p>The worker is driven by a fixed-delay sweep over the task table. The
 * {@code FULFILLMENT_DUE} outbox event is published for observability and for a
 * future prompt wake-up, but nothing consumes it yet: the sweep is the only
 * trigger today, so a missing or duplicated event changes nothing. The row
 * decides what is due, which is why the sweep alone is sufficient.
 *
 * <p>Each unit is claimed before its external call. The claim is a conditional
 * update with an expiry, so two instances cannot run the same call and a crashed
 * instance's unit becomes claimable again — the sweep offers it back once the
 * lease lapses. A unit that cannot be finished is recorded against that unit
 * alone; the batch continues, because one poison unit must not starve the ones
 * behind it.
 */
public final class FulfillmentWorker {

    private final FulfillmentTaskRepository tasks;
    private final FulfillmentExecutor executor;
    private final String workerId;
    private final Duration lease;
    private final Duration baseBackoff;
    private final int maxAttempts;
    private final Clock clock;

    public FulfillmentWorker(FulfillmentTaskRepository tasks, FulfillmentExecutor executor,
            String workerId, Duration lease, Duration baseBackoff, int maxAttempts, Clock clock) {
        this.tasks = tasks;
        this.executor = executor;
        this.workerId = workerId;
        this.lease = lease;
        this.baseBackoff = baseBackoff;
        this.maxAttempts = maxAttempts;
        this.clock = clock;
    }

    /**
     * Attempts up to {@code limit} due units.
     *
     * @return how many units this call attempted, whether or not they finished
     */
    public int runOnce(int limit) {
        List<FulfillmentTask> due = tasks.due(clock.instant(), limit);
        int attempted = 0;
        for (FulfillmentTask task : due) {
            if (!executor.canExecute(task)) {
                // Leave physical units unclaimed so a merchant can ship them
                // while no carrier is wired.
                continue;
            }
            Instant now = clock.instant();
            if (!tasks.claim(task.taskId(), workerId, now, now.plus(lease))) {
                // Another instance got there first, or the unit moved. Not a
                // failure: the row is the authority and it is still open.
                continue;
            }
            attempted++;
            try {
                executor.execute(task);
            } catch (TaskMovedException moved) {
                // Another worker advanced this unit first — usually because this
                // one's lease expired and a second claimed it. The winner's
                // terminal state is the truth; retrying would undo it.
                continue;
            } catch (BillingRefusalException refused) {
                // A definite answer: retrying cannot change it.
                tasks.fail(task.taskId(), workerId, refused.getMessage(), clock.instant());
            } catch (IllegalArgumentException invalid) {
                // The captured snapshot cannot be repaired by retrying.
                tasks.fail(task.taskId(), workerId, invalid.getMessage(), clock.instant());
            } catch (ShipmentUnavailableException unavailable) {
                // Nothing left the warehouse; keep it READY for a carrier.
                tasks.release(task.taskId(), workerId, unavailable.getMessage(), clock.instant(),
                        clock.instant().plus(baseBackoff));
            } catch (ExternalOutcomeUnknownException unknown) {
                backOff(task, unknown);
            } catch (RuntimeException unexpected) {
                // An unexpected error is still not proof the call did not
                // commit, so it is treated as unknown rather than failed.
                backOff(task, unexpected);
            }
        }
        return attempted;
    }

    /**
     * Reschedules an unknown outcome, or ends it after enough attempts.
     *
     * <p>An unknown outcome is retried with the same stable reference, on an
     * exponential backoff capped at the base delay times 64. After
     * {@code maxAttempts} the unit is terminal: a unit that never succeeds must
     * not occupy every sweep forever, and an operator can see it as FAILED.
     */
    private void backOff(FulfillmentTask task, RuntimeException failure) {
        int attempts = task.attempts() + 1;
        if (attempts >= maxAttempts) {
            tasks.fail(task.taskId(), workerId, failure.getMessage(), clock.instant());
            return;
        }
        long multiplier = Math.min(1L << Math.min(attempts - 1, 6), 64L);
        tasks.reschedule(task.taskId(), workerId, failure.getMessage(), clock.instant(),
                clock.instant().plus(baseBackoff.multipliedBy(multiplier)));
    }
}
