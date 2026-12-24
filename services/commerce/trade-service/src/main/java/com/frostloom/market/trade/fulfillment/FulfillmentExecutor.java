package com.frostloom.market.trade.fulfillment;

/**
 * Executes one fulfilment task, exactly once per logical unit.
 *
 * <p>The protocol is the same for every kind, because the hazard is the same:
 * the external call may commit and then lose its response. So the executor
 * never treats "no answer" as "did not happen".
 *
 * <ol>
 *   <li><b>Capture first.</b> The kind, amount, plan and tenant are written to
 *       an immutable payload before the call. Every later attempt reads that
 *       payload, never the mutable task row, so an operator edit cannot change
 *       what is replayed.
 *   <li><b>One stable reference.</b> Every attempt for a unit carries the same
 *       {@link FulfillmentRef}. Billing's unique key on that reference is what
 *       makes the second attempt a no-op rather than a second grant.
 *   <li><b>Unknown is a state, not a failure.</b> A timeout is recorded as
 *       {@code RESULT_UNKNOWN} and the same reference is retried. Billing's
 *       {@code created=false} (or {@code activated=false}) is a success: the
 *       grant already happened.
 *   <li><b>Terminal is terminal.</b> A delivered task is never executed again,
 *       so a redelivered wake-up cannot grant twice.
 * </ol>
 */
public final class FulfillmentExecutor {

    private final FulfillmentTaskRepository tasks;
    private final BillingPort billing;
    private final PhysicalShipPort shipments;

    public FulfillmentExecutor(FulfillmentTaskRepository tasks, BillingPort billing,
            PhysicalShipPort shipments) {
        this.tasks = tasks;
        this.billing = billing;
        this.shipments = shipments;
    }

    /** Whether this deployment can execute the task's kind right now. */
    public boolean canExecute(FulfillmentTask task) {
        return !"PHYSICAL".equals(task.kind()) || shipments.configured();
    }

    /** Executes (or resumes) the task. */
    public void execute(FulfillmentTask task) {
        FulfillmentTask current = tasks.find(task.taskId()).orElse(task);
        if (isTerminal(current.state())) {
            return;
        }
        // The capture is the authority. It is written once, before the first
        // external call; every later attempt reads it rather than the mutable
        // row, so an operator edit cannot change what is replayed.
        FulfillmentCapture capture = tasks.capture(current.taskId()).orElseGet(() -> {
            tasks.capture(current.taskId(), current.kind());
            return tasks.capture(current.taskId())
                    .orElseThrow(() -> new IllegalStateException(
                            "capture for task " + current.taskId() + " was not persisted"));
        });
        String kind = capture.kind();
        validate(current, capture);

        FulfillmentRef ref = new FulfillmentRef(kind, current.orderId(), current.lineId());
        switch (kind) {
            case "AI_CREDIT" -> credit(current, capture, ref);
            case "SUBSCRIPTION" -> subscribe(current, capture, ref);
            case "PHYSICAL" -> ship(current, ref);
            default -> throw new IllegalArgumentException("unknown fulfilment kind: " + kind);
        }
    }

    /**
     * Reverses an AI grant, returning what Billing actually gave back.
     *
     * <p>The buyer may have spent part of the balance, so the returned amount is
     * Billing's {@code min(asked, balance)}. Recording the asked amount would
     * overstate the reversal and make the ledger disagree with the funds
     * authority.
     */
    public long reverse(FulfillmentTask task, long amountCents, String refundRef) {
        BillingPort.RefundOutcome outcome = billing.refund(task.tenantId(), amountCents, refundRef);
        tasks.recordReversed(task.taskId(), outcome.refundedCents());
        return outcome.refundedCents();
    }

    private void credit(FulfillmentTask task, FulfillmentCapture capture, FulfillmentRef ref) {
        BillingPort.CreditOutcome outcome;
        try {
            outcome = billing.credit(capture.tenantId(), capture.amountCents(), ref);
        } catch (BillingRefusalException refused) {
            // A definite refusal is an answer, not ambiguity; retrying it would
            // hide the error.
            throw refused;
        } catch (RuntimeException unknown) {
            markUnknown(task);
            throw new ExternalOutcomeUnknownException("billing credit for " + ref.encode()
                    + " has an unknown outcome: " + unknown.getMessage());
        }
        // created=false is Billing saying the same reference already credited:
        // that is the replay converging, not a failure.
        complete(task, "DELIVERED", capture.amountCents());
    }

    private void subscribe(FulfillmentTask task, FulfillmentCapture capture, FulfillmentRef ref) {
        BillingPort.SubscriptionOutcome outcome;
        try {
            outcome = billing.activateSubscription(capture.tenantId(), capture.planId(), ref);
        } catch (BillingRefusalException refused) {
            throw refused;
        } catch (RuntimeException unknown) {
            markUnknown(task);
            throw new ExternalOutcomeUnknownException("subscription activation for " + ref.encode()
                    + " has an unknown outcome: " + unknown.getMessage());
        }
        // activated=false is the same reference already activated; the cycle is
        // open, which is what the buyer paid for.
        complete(task, "DELIVERED", 0L);
    }

    private void ship(FulfillmentTask task, FulfillmentRef ref) {
        String trackingRef;
        try {
            trackingRef = shipments.ship(task.orderId(), task.lineId(), task.quantity(), ref);
        } catch (ShipmentUnavailableException unavailable) {
            // No carrier exists, so nothing was handed over. The unit stays
            // READY rather than pretending a parcel is in transit.
            throw unavailable;
        } catch (RuntimeException unknown) {
            markUnknown(task);
            throw new ExternalOutcomeUnknownException("shipment for " + ref.encode()
                    + " has an unknown outcome: " + unknown.getMessage());
        }
        if (trackingRef == null || trackingRef.isBlank()) {
            // The carrier accepted the parcel but gave nothing to trace it by.
            // That is an unknown outcome, not a shipment.
            markUnknown(task);
            throw new ExternalOutcomeUnknownException("shipment for " + ref.encode()
                    + " returned no tracking reference");
        }
        // The SHIPPED state and the carrier's reference are one write. Two
        // writes would leave a reference on a task that is not SHIPPED if the
        // second failed, and the retry would ship the parcel again.
        tasks.completeShipped(task.taskId(), task.version(), trackingRef);
        if (tasks.openUnitsInGroup(task.groupId(), task.taskId()) == 0) {
            tasks.closeGroup(task.groupId());
        }
    }

    private void validate(FulfillmentTask task, FulfillmentCapture capture) {
        switch (capture.kind()) {
            case "AI_CREDIT" -> {
                if (capture.amountCents() <= 0) {
                    throw new IllegalArgumentException("a credit needs a positive amount: task "
                            + task.taskId());
                }
            }
            case "SUBSCRIPTION" -> {
                if (capture.planId() <= 0) {
                    throw new IllegalArgumentException("a subscription needs a plan: task " + task.taskId());
                }
            }
            case "PHYSICAL" -> {
                if (task.quantity() <= 0) {
                    throw new IllegalArgumentException("a shipment needs a quantity: task " + task.taskId());
                }
            }
            default -> throw new IllegalArgumentException("unknown fulfilment kind: " + capture.kind());
        }
    }

    private void markUnknown(FulfillmentTask task) {
        // The attempt counter belongs to the worker's reschedule, which is the
        // one place a retry is scheduled. Bumping it here too would halve the
        // configured retry budget.
        tasks.save(task.withState("RESULT_UNKNOWN", task.attempts()));
    }

    private void complete(FulfillmentTask task, String state, long deliveredCents) {
        if ("DELIVERED".equals(state)) {
            // The terminal state and its effect are one write: a crash between
            // them would strand a grant outside Trade's ledger, and a terminal
            // unit is never revisited.
            tasks.completeDelivered(task.taskId(), task.version(), deliveredCents);
        } else {
            tasks.save(task.withState(state, task.attempts() + 1));
        }
        // The group finishes only when every unit has a terminal result. A
        // single line confirming is not the group completing.
        if (tasks.openUnitsInGroup(task.groupId(), task.taskId()) == 0) {
            tasks.closeGroup(task.groupId());
        }
    }

    private static boolean isTerminal(String state) {
        return switch (state) {
            case "DELIVERED", "SHIPPED", "CANCELLED", "FAILED" -> true;
            default -> false;
        };
    }
}
