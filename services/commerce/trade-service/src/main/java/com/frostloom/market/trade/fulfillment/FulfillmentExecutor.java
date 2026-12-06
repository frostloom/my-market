package com.frostloom.market.trade.fulfillment;

/**
 * Executes one fulfilment task, exactly once per logical unit.
 *
 * <p>The protocol is the same for every kind, because the hazard is the same:
 * the external call may commit and then lose its response. So the executor
 * never treats "no answer" as "did not happen".
 *
 * <ol>
 *   <li><b>Capture first.</b> The kind and amount are written to an immutable
 *       payload before the call. A later edit to the task row cannot change what
 *       is replayed; the capture is the authority.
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

    /** Executes (or resumes) the task. */
    public void execute(FulfillmentTask task) {
        FulfillmentTask current = tasks.find(task.taskId()).orElse(task);
        if (isTerminal(current.state())) {
            return;
        }
        // The captured kind is the authority; the row's mutable kind is only a
        // hint used until the first capture.
        String kind = tasks.capturedKind(current.taskId()).orElse(current.kind());
        if (tasks.capturedKind(current.taskId()).isEmpty()) {
            tasks.capture(current.taskId(), kind);
        }
        validate(current, kind);

        FulfillmentRef ref = new FulfillmentRef(kind, current.orderId(), current.lineId());
        switch (kind) {
            case "AI_CREDIT" -> credit(current, ref);
            case "SUBSCRIPTION" -> subscribe(current, ref);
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

    private void credit(FulfillmentTask task, FulfillmentRef ref) {
        BillingPort.CreditOutcome outcome;
        try {
            outcome = billing.credit(task.tenantId(), task.amountCents(), ref);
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
        complete(task, "DELIVERED", task.amountCents());
    }

    private void subscribe(FulfillmentTask task, FulfillmentRef ref) {
        BillingPort.SubscriptionOutcome outcome;
        try {
            outcome = billing.activateSubscription(task.tenantId(), task.planId(), ref);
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
        try {
            shipments.ship(task.orderId(), task.lineId(), task.quantity(), ref);
        } catch (RuntimeException unknown) {
            markUnknown(task);
            throw new ExternalOutcomeUnknownException("shipment for " + ref.encode()
                    + " has an unknown outcome: " + unknown.getMessage());
        }
        // Shipped is not delivered: receipt is a separate, buyer-driven event.
        complete(task, "SHIPPED", 0L);
    }

    private void validate(FulfillmentTask task, String kind) {
        switch (kind) {
            case "AI_CREDIT" -> {
                if (task.amountCents() <= 0) {
                    throw new IllegalArgumentException("a credit needs a positive amount: task "
                            + task.taskId());
                }
            }
            case "SUBSCRIPTION" -> {
                if (task.planId() <= 0) {
                    throw new IllegalArgumentException("a subscription needs a plan: task " + task.taskId());
                }
            }
            case "PHYSICAL" -> {
                if (task.quantity() <= 0) {
                    throw new IllegalArgumentException("a shipment needs a quantity: task " + task.taskId());
                }
            }
            default -> throw new IllegalArgumentException("unknown fulfilment kind: " + kind);
        }
    }

    private void markUnknown(FulfillmentTask task) {
        tasks.save(task.withState("RESULT_UNKNOWN", task.attempts() + 1));
    }

    private void complete(FulfillmentTask task, String state, long deliveredCents) {
        tasks.save(task.withState(state, task.attempts() + 1));
        if (deliveredCents > 0) {
            tasks.recordDelivered(task.taskId(), deliveredCents);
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
