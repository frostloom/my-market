package com.frostloom.market.trade.seckill;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.ForbiddenException;
import java.time.Clock;
import java.util.List;
import java.util.NoSuchElementException;

/**
 * The platform's view of a seckill campaign.
 *
 * <p>Three reads and one command. The reads answer the questions an operator has
 * while a campaign is live — how much of each allocation is still sellable, what
 * became an order, which commands the consumer refused. The command is the
 * campaign end: it existed on {@link SeckillOrderConsumer} but nothing could
 * reach it, so a finished campaign's unsold units stayed in the campaign bucket
 * forever.
 *
 * <p>All four are the platform's. A merchant who could close a campaign would
 * move stock between the campaign and ordinary ledgers, and one who could read
 * the poison log would see every shop's rejected commands.
 */
public final class SeckillOperationsService {

    private final SeckillOperationsRepository operations;
    private final SeckillOrderRepository allocations;
    private final SeckillOrderConsumer orders;
    private final AuditTrail audit;
    private final Clock clock;

    public SeckillOperationsService(SeckillOperationsRepository operations,
            SeckillOrderRepository allocations, SeckillOrderConsumer orders, AuditTrail audit,
            Clock clock) {
        this.operations = operations;
        this.allocations = allocations;
        this.orders = orders;
        this.audit = audit;
        this.clock = clock;
    }

    /** Allocations, optionally narrowed to one campaign. */
    public List<SeckillOperationsRepository.Campaign> campaigns(Actor actor, Long activityId,
            int limit) {
        requireOperator(actor);
        return operations.campaigns(activityId, clamp(limit));
    }

    /** One allocation's reservations. */
    public List<SeckillOperationsRepository.Reservation> reservations(Actor actor,
            long allocationId, int limit) {
        requireOperator(actor);
        return operations.reservations(allocationId, clamp(limit));
    }

    /** Messages the consumer refused, newest first. */
    public List<SeckillOperationsRepository.PoisonMessage> poison(Actor actor, int limit) {
        requireOperator(actor);
        return operations.poison(clamp(limit));
    }

    /**
     * Ends a campaign and returns its unsold remainder to ordinary stock.
     *
     * <p>The consumer's own rules decide what may be closed: an unknown
     * allocation and an allocation from another activity are both refused
     * there, so this does not duplicate them. The audit entry is written after
     * the return and carries the quantity that actually went back — the number
     * an operator has to reconcile against the ordinary ledger.
     *
     * <p>{@code clock} is not used to decide anything here; it is carried so the
     * audit entry can name when the close happened without re-reading the wall
     * clock, which keeps the service testable.
     */
    public CloseResult close(Actor actor, long allocationId, long activityId) {
        requireOperator(actor);
        // Read first: the consumer's refusal for an unknown allocation is an
        // IllegalStateException, and the controller would answer that with a
        // 409. A missing row is a 404, and the distinction is what tells an
        // operator "wrong id" apart from "wrong state".
        allocations.findAllocation(allocationId)
                .orElseThrow(() -> new NoSuchElementException(
                        "allocation " + allocationId + " was never issued by Trade"));
        long returned = orders.closeCampaign(allocationId, activityId);
        audit.record(new AuditTrail.Entry(actor.subjectId(), "seckill", allocationId,
                "seckill.close", "activity=" + activityId + " returned=" + returned));
        return new CloseResult(allocationId, activityId, returned, clock.instant());
    }

    private static void requireOperator(Actor actor) {
        if (!actor.platformOperator()) {
            throw new ForbiddenException(actor.subjectId()
                    + " is not a platform operator; the seckill view is the platform's");
        }
    }

    /** A page of a campaign's rows; an operator does not need every row at once. */
    private static int clamp(int limit) {
        if (limit <= 0) {
            return 100;
        }
        return Math.min(limit, 500);
    }

    /** What a campaign close returned to ordinary stock. */
    public record CloseResult(long allocationId, long activityId, long returnedQuantity,
            java.time.Instant closedAt) {
    }
}
