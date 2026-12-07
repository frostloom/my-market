package com.frostloom.market.trade.fulfillment;

/**
 * The task moved under this worker: another writer advanced it first.
 *
 * <p>This is deliberately distinct from an unknown external outcome. It means
 * the unit was already resolved by whoever won the race — usually a second
 * worker that claimed it after this one's lease expired — so retrying would
 * undo the winner's terminal state. The worker must stop and leave the row
 * alone.
 *
 * <p>It extends {@link IllegalStateException} because it is still a refused
 * state transition; the type exists so the worker can tell it apart from a
 * genuine dependency failure without parsing messages.
 */
public class TaskMovedException extends IllegalStateException {

    private static final long serialVersionUID = 1L;

    public TaskMovedException(String message) {
        super(message);
    }
}
