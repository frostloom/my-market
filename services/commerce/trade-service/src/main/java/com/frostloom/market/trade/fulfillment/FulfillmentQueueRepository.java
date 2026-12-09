package com.frostloom.market.trade.fulfillment;

import java.time.Instant;
import java.util.List;
import java.util.Optional;

/**
 * The operator's read of the fulfilment queue, and its one write.
 *
 * <p>Separate from {@link FulfillmentTaskRepository} because it serves a
 * different audience: the worker's port is about executing a unit, this one is
 * about seeing why it stopped and putting it back. Keeping them apart also
 * means a test fake for the worker does not have to grow operator methods.
 */
public interface FulfillmentQueueRepository {

    /**
     * Units for the operator's queue, oldest first.
     *
     * <p>{@code state} of {@code null} means everything not yet resolved:
     * delivered, shipped and cancelled are results the buyer already sees, so
     * they are left out. A named state narrows to exactly that state, FAILED
     * included.
     */
    List<FulfillmentUnit> queue(String state, int limit);

    Optional<FulfillmentUnit> find(long taskId);

    /**
     * Puts an unfinished unit back at the head of the queue.
     *
     * <p>Conditional on the version the operator read and on the unit still
     * being one of the retryable states, so a second operator clicking on a row
     * another already revived loses instead of double-scheduling. Clearing
     * {@code attempts} is what gives a poisoned unit a fresh budget; leaving the
     * old error would make the next sweep look like a repeat of the last one.
     *
     * @return whether the row moved
     */
    boolean reopen(long taskId, long expectedVersion, Instant now);
}
