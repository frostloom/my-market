package com.frostloom.market.trade.payment;

import java.time.Instant;
import java.util.Optional;

/**
 * The durable deadline task for an order.
 *
 * <p>A delayed RocketMQ message only wakes a worker; this row's {@code dueAt},
 * {@code status} and {@code generation} decide whether the order is actually
 * closed. A paid order is not due, and a task whose generation moved on is not
 * the caller's to act on.
 */
public interface DeadlineTaskRepository {

    /**
     * Writes the pending task for a checkout and returns its id.
     *
     * <p>Creation is idempotent on the checkout: a second begin-payment for the
     * same checkout must not schedule a second deadline that could close it
     * while the first is still being paid.
     */
    long create(long checkoutId, Instant dueAt);

    Optional<Task> findTask(long taskId);

    /** Pending tasks whose due time has passed, oldest first. */
    java.util.List<Task> dueBefore(java.time.Instant now);

    void save(Task task);

    /** The deadline task row. */
    record Task(long taskId, long checkoutId, Instant dueAt, String status, long generation,
            int attempts, boolean poisoned) {

        public Task withStatus(String newStatus, int newAttempts) {
            return new Task(taskId, checkoutId, dueAt, newStatus, generation, newAttempts, poisoned);
        }
    }
}
