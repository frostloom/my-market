package com.frostloom.market.trade.aftersale;

import com.frostloom.market.trade.fulfillment.BillingPort;
import com.frostloom.market.trade.fulfillment.BillingRefusalException;
import com.frostloom.market.trade.fulfillment.ExternalOutcomeUnknownException;
import java.util.List;

/**
 * After-sale requests, merchant decisions and partial refunds.
 *
 * <p>The budget is the whole point. A line has a quantity and a paid amount, and
 * every request against it — pending, approved or in flight — occupies both.
 * The check is therefore not "how many units are left" but "how many are not
 * already spoken for", and it has to happen in the same write that creates the
 * request, or two concurrent buyers-of-one-line can both spend the last unit.
 *
 * <p>A refund is by quantity, but money is by unit and a line does not always
 * divide evenly. {@link RefundAllocation} gives each unit a stable amount, so
 * several partial refunds sum to exactly the line's paid amount — never a fen
 * more or less than a single full refund would have returned.
 *
 * <p>The merchant's approval is not the channel's success. Approval releases
 * the request to {@code REFUNDING}; only the channel's confirmation makes it
 * {@code SUCCEEDED}. An unknown channel answer is a state, not a failure, and is
 * retried with the same refund reference so the channel's own key makes the
 * second attempt a no-op.
 *
 * <p>An AI line has two ledgers to settle. Billing must reverse the grant and
 * the channel must return the cash; they cannot commit atomically, so Billing
 * goes first and a refusal stops the channel before any cash moves.
 */
public final class AfterSaleService {

    private final AfterSaleRepository requests;
    private final PaidLinePort lines;
    private final RefundChannel channel;
    private final BillingPort billing;

    public AfterSaleService(AfterSaleRepository requests, PaidLinePort lines, RefundChannel channel,
            BillingPort billing) {
        this.requests = requests;
        this.lines = lines;
        this.channel = channel;
        this.billing = billing;
    }

    /**
     * Creates an after-sale request against a paid line.
     *
     * <p>The buyer is the authenticated subject; the line must be theirs, paid,
     * and have enough unspent units.
     */
    public long requestAfterSale(String subjectId, long orderLineId, int quantity, String reason) {
        if (quantity <= 0) {
            throw new IllegalArgumentException("an after-sale must cover at least one unit");
        }
        PaidLinePort.Line line = lines.findLine(orderLineId)
                .orElseThrow(() -> new IllegalStateException("no order line " + orderLineId));
        if (!line.subjectId().equals(subjectId)) {
            throw new IllegalStateException("line " + orderLineId + " does not belong to " + subjectId);
        }
        if (!"PAID".equals(line.state())) {
            throw new IllegalStateException("line " + orderLineId + " was not paid");
        }
        if (quantity > line.quantity()) {
            throw new IllegalArgumentException("requested " + quantity + " units of a "
                    + line.quantity() + "-unit line");
        }
        int remaining = (int) line.quantity()
                - requests.reservedQuantity(orderLineId)
                - requests.refundedQuantity(orderLineId);
        if (quantity > remaining) {
            throw new IllegalStateException("line " + orderLineId + " has only " + remaining
                    + " units left to refund");
        }
        long refundCents = RefundAllocation.refundFor(line.paidCents(), line.quantity(),
                requests.refundedQuantity(orderLineId), quantity);
        return requests.reserveAndCreate(orderLineId, subjectId, line.shopId(), quantity, reason,
                refundCents);
    }

    /**
     * Applies a merchant's decision.
     *
     * <p>The actor must be an operator of the line's shop; the version must be
     * the one the merchant read, so two operators cannot both decide one request.
     */
    public void merchantDecision(String shopActor, long requestId, AfterSaleDecision decision,
            long expectedVersion) {
        AfterSaleRepository.Request request = requests.find(requestId)
                .orElseThrow(() -> new IllegalStateException("no after-sale request " + requestId));
        PaidLinePort.Line line = lines.findLine(request.lineId())
                .orElseThrow(() -> new IllegalStateException("no order line " + request.lineId()));
        if (!shopActor.startsWith("shop:" + line.shopId() + ":")) {
            throw new IllegalStateException(shopActor + " is not an operator of shop " + line.shopId());
        }
        if (request.version() != expectedVersion) {
            throw new IllegalStateException("request " + requestId + " is at version "
                    + request.version() + ", not " + expectedVersion);
        }
        if (!"REQUESTED".equals(request.status())) {
            throw new IllegalStateException("request " + requestId + " is " + request.status());
        }
        // Approval changes the status, not the execution lease. The generation
        // exists to separate two workers waking for one refund; the approval
        // itself is serialised by the version check above.
        if (decision == AfterSaleDecision.APPROVE) {
            requests.save(request.withStatus("REFUNDING", request.generation()));
        } else {
            requests.saveRejecting(request.withStatus("REJECTED", request.generation()));
        }
    }

    /**
     * Executes an approved refund.
     *
     * <p>The generation is the lease: a worker that read generation N and wakes
     * after another worker advanced it must not act. A succeeded refund is
     * terminal and is never submitted again.
     */
    public void executeRefund(long refundId, long generation) {
        AfterSaleRepository.Request request = requests.find(refundId)
                .orElseThrow(() -> new IllegalStateException("no after-sale request " + refundId));
        // A succeeded refund is terminal, and that is checked before the
        // lease: a redelivered wake-up must be a no-op even when it carries an
        // old generation.
        if ("SUCCEEDED".equals(request.status())) {
            return;
        }
        if (request.generation() != generation) {
            throw new IllegalStateException("request " + refundId + " generation " + generation
                    + " was superseded by " + request.generation());
        }
        if (!"REFUNDING".equals(request.status()) && !"REFUND_UNKNOWN".equals(request.status())) {
            throw new IllegalStateException("request " + refundId + " is not approved for refund ("
                    + request.status() + ")");
        }
        long lineId = request.lineId();
        PaidLinePort.Line line = lines.findLine(lineId)
                .orElseThrow(() -> new IllegalStateException("no order line " + lineId));

        // Billing first: a refusal must stop the cash from moving, or the two
        // ledgers disagree by the whole amount.
        if ("AI_CREDIT".equals(line.kind())) {
            // Billing's reference is per line and quantity, so a retried
            // reversal of the same units is the same key. A partial reversal
            // returns less than was asked; that amount is the record.
            String reverseRef = "mall-refund:" + lineId + ":" + request.quantity();
            BillingPort.RefundOutcome outcome = billing.refund(line.tenantId(), request.refundCents(),
                    reverseRef);
            requests.recordReversed(refundId, outcome.refundedCents());
        }

        // Re-read after the reversal so the terminal write carries the amount
        // the reversal just recorded; the record is a separate column update.
        AfterSaleRepository.Request settled = requests.find(refundId).orElseThrow();

        String refundRef = "mall-refund:" + request.lineId() + ":" + request.quantity();
        long refunded;
        try {
            refunded = channel.refund(refundId, request.refundCents(), refundRef);
        } catch (ChannelRefusalException refused) {
            // The budget stays occupied; the request is still REFUNDING.
            throw refused;
        } catch (RuntimeException unknown) {
            requests.save(request.withStatus("REFUND_UNKNOWN", generation));
            throw new ExternalOutcomeUnknownException("channel refund " + refundRef
                    + " has an unknown outcome: " + unknown.getMessage());
        }
        requests.recordRefunded(settled.lineId(), settled.quantity());
        // Success is terminal; the lease is not advanced, because there is no
        // further unit of work for a newer generation to own.
        requests.save(settled.withStatus("SUCCEEDED", generation));
    }
}
