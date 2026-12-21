package com.frostloom.market.trade.aftersale;

import com.frostloom.market.trade.checkout.CouponPort;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.fulfillment.BillingPort;
import com.frostloom.market.trade.fulfillment.BillingRefusalException;
import com.frostloom.market.trade.analytics.TradeFactRecorder;
import com.frostloom.market.trade.fulfillment.ExternalOutcomeUnknownException;
import java.time.Instant;
import java.util.List;
import java.util.NoSuchElementException;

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
 * <p>An AI line has two ledgers to settle. Billing must settle the grant —
 * reversed for a credit line, cancelled for a subscription, where the market's
 * "a refund is a cancellation" rule leaves the paid period with the buyer and
 * only stops the renewal — and the channel must return the cash. The two
 * cannot commit atomically, so Billing goes first and a refusal stops the
 * channel before any cash moves.
 */
public final class AfterSaleService {

    private final AfterSaleRepository requests;
    private final PaidLinePort lines;
    private final RefundChannel channel;
    private final BillingPort billing;
    private final com.frostloom.market.merchant.ShopMembershipService memberships;
    private final TradeFactRecorder facts;
    private final RefundTransactions transactions;
    private final CouponPort coupons;

    public AfterSaleService(AfterSaleRepository requests, PaidLinePort lines, RefundChannel channel,
            BillingPort billing, com.frostloom.market.merchant.ShopMembershipService memberships) {
        this(requests, lines, channel, billing, memberships, TradeFactRecorder.none(),
                RefundTransactions.direct(), CouponPort.none());
    }

    public AfterSaleService(AfterSaleRepository requests, PaidLinePort lines, RefundChannel channel,
            BillingPort billing, com.frostloom.market.merchant.ShopMembershipService memberships,
            TradeFactRecorder facts, RefundTransactions transactions) {
        this(requests, lines, channel, billing, memberships, facts, transactions, CouponPort.none());
    }

    public AfterSaleService(AfterSaleRepository requests, PaidLinePort lines, RefundChannel channel,
            BillingPort billing, com.frostloom.market.merchant.ShopMembershipService memberships,
            TradeFactRecorder facts, RefundTransactions transactions, CouponPort coupons) {
        this.requests = requests;
        this.lines = lines;
        this.channel = channel;
        this.billing = billing;
        this.memberships = memberships;
        this.facts = facts;
        this.transactions = transactions;
        this.coupons = coupons;
    }

    /**
     * Creates an after-sale request against a paid line.
     *
     * <p>The buyer is the authenticated subject; the line must be theirs, paid,
     * and have enough unspent units.
     *
     * <p>{@code commandKey} is the caller's idempotency token: a retried command
     * carries the same key and returns the original request. It is deliberately
     * not derived from the reason or quantity — a buyer refunding a second unit
     * with the same reason is making a second request, not repeating the first.
     *
     * <p>The refund amount is computed from the units already <em>occupied</em>
     * (reserved or refunded), not only those already settled. Two requests
     * created before either settles must claim different units, or their partial
     * refunds sum to more than the line was paid.
     */
    public long requestAfterSale(String subjectId, long orderLineId, int quantity, String reason,
            String commandKey) {
        return requestAfterSale(subjectId, orderLineId, quantity, reason, commandKey, List.of());
    }

    /**
     * Files an after-sale request with buyer-uploaded evidence references.
     *
     * <p>The references are validated with the same URL rules as product media
     * and capped at {@link com.frostloom.market.media.MediaReferences#MAX_REFERENCES}.
     */
    public long requestAfterSale(String subjectId, long orderLineId, int quantity, String reason,
            String commandKey, List<String> evidenceRefs) {
        List<String> evidence = com.frostloom.market.media.MediaReferences.normalize(
                evidenceRefs, com.frostloom.market.media.MediaReferences.MAX_REFERENCES);
        if (quantity <= 0) {
            throw new IllegalArgumentException("an after-sale must cover at least one unit");
        }
        if (commandKey == null || commandKey.isBlank()) {
            throw new IllegalArgumentException("an after-sale command needs an idempotency key");
        }
        if (reason == null || reason.isBlank()) {
            throw new IllegalArgumentException("an after-sale request needs a reason");
        }
        PaidLinePort.Line line = lines.findLine(orderLineId)
                .orElseThrow(() -> new NoSuchElementException("no order line " + orderLineId));
        if (!line.subjectId().equals(subjectId)) {
            throw new ForbiddenException("line " + orderLineId + " does not belong to " + subjectId);
        }
        if (!"PAID".equals(line.state())) {
            throw new IllegalStateException("line " + orderLineId + " was not paid");
        }
        if (quantity > line.quantity()) {
            throw new IllegalArgumentException("requested " + quantity + " units of a "
                    + line.quantity() + "-unit line");
        }
        int reserved = requests.reservedQuantity(orderLineId);
        int refunded = requests.refundedQuantity(orderLineId);
        int remaining = (int) line.quantity() - reserved - refunded;
        if (quantity > remaining) {
            throw new IllegalStateException("line " + orderLineId + " has only " + remaining
                    + " units left to refund");
        }
        // The offset is the units already occupied, so a pending request's
        // units are not claimed a second time.
        long refundCents = RefundAllocation.refundFor(line.paidCents(), line.quantity(),
                reserved + refunded, quantity);
        return requests.reserveAndCreate(orderLineId, subjectId, line.shopId(), quantity, reason,
                commandKey, reserved + refunded, refundCents, evidence);
    }

    /** The current persisted state of an after-sale request. */
    public String requestStatus(long requestId) {
        return requests.find(requestId).map(AfterSaleRepository.Request::status).orElse("REQUESTED");
    }

    /**
     * Applies a merchant's decision.
     *
     * <p>The actor is the verified subject, and the authority is that
     * subject's membership of the <em>line's</em> shop, read per request. A
     * shop id the caller supplied proves nothing: it is their own claim, and
     * the only shop whose requests they may decide is the one they belong to.
     *
     * <p>The version must be the one the merchant read, so two operators cannot
     * both decide one request.
     */
    public void merchantDecision(String subjectId, long requestId, AfterSaleDecision decision,
            long expectedVersion) {
        AfterSaleRepository.Request request = requests.find(requestId)
                .orElseThrow(() -> new NoSuchElementException("no after-sale request " + requestId));
        PaidLinePort.Line line = lines.findLine(request.lineId())
                .orElseThrow(() -> new NoSuchElementException("no order line " + request.lineId()));
        com.frostloom.market.merchant.Decision allowed = memberships.authorize(subjectId,
                line.shopId(), com.frostloom.market.merchant.ShopPermission.MANAGE_ORDERS);
        if (!allowed.allowed()) {
            throw new ForbiddenException(subjectId + " may not decide after-sales for shop "
                    + line.shopId() + ": " + allowed.reason());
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
                .orElseThrow(() -> new NoSuchElementException("no after-sale request " + refundId));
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
                .orElseThrow(() -> new NoSuchElementException("no order line " + lineId));

        // An AI line's refund has to name the tenant it reverses. The grant
        // path refuses to schedule a line without one (FulfillmentScheduler),
        // and the same guard belongs here: Billing answers tenant_id must be
        // positive, which reads as a caller bug rather than the data defect it
        // is. A line that got this far without a workspace is a row that should
        // never have been granted, and the operator needs to see that.
        if (("AI_CREDIT".equals(line.kind()) || "SUBSCRIPTION".equals(line.kind()))
                && line.tenantId() <= 0) {
            throw new IllegalStateException("line " + lineId
                    + " has no beneficiary workspace; an AI refund needs a target tenant");
        }

        // Billing first: a refusal must stop the cash from moving, or the two
        // ledgers disagree by the whole amount.
        if ("AI_CREDIT".equals(line.kind())) {
            // Billing's reference is the request's stable reference, so a
            // retried reversal of the same request is the same key and two
            // distinct requests never share one. A partial reversal returns
            // less than was asked; that amount is the record.
            BillingPort.RefundOutcome outcome = billing.refund(line.tenantId(), request.refundCents(),
                    request.refundRef());
            requests.recordReversed(refundId, outcome.refundedCents());
        } else if ("SUBSCRIPTION".equals(line.kind())) {
            // A subscription refund is a cancellation, not a reversal: Billing
            // keeps the period the buyer already paid for and stops the
            // renewal, so no cash moves and nothing is recorded as reversed.
            // The cancellation still has to happen before the channel refund,
            // for the same reason the credit reversal does — a renewal that
            // survived a refunded order would keep charging a tenant for an
            // order the market has given back.
            //
            // The reference is the request's own stable one, so a retry of this
            // request is the same audit anchor. Billing converges on the
            // subscription's state, so a replay of an already-cancelled
            // subscription answers cancelled=false and this stays a no-op.
            billing.cancelSubscription(line.tenantId(), request.refundRef());
        }

        // Re-read after the reversal so the terminal write carries the amount
        // the reversal just recorded; the record is a separate column update.
        AfterSaleRepository.Request settled = requests.find(refundId).orElseThrow();

        String refundRef = request.refundRef();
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
        // Success is terminal; the lease is not advanced, because there is no
        // further unit of work for a newer generation to own. The refunded
        // budget, terminal status and analytics fact commit together.
        Instant occurredAt = Instant.now();
        transactions.inTransaction(() -> {
            requests.recordRefunded(settled.lineId(), settled.quantity());
            requests.save(settled.withStatus("SUCCEEDED", generation));
            recordCouponCompensationIntents(settled, line);
            facts.refundSucceeded(settled.requestId(), line.merchantOrderId(), line.lineNo(),
                    line.checkoutId(), settled.subjectId(), settled.shopId(), line.productId(),
                    settled.quantity(), settled.refundCents(), "paid-line-merchandise",
                    occurredAt);
        });
        // The refund is already SUCCEEDED and must stay that way. Coupon
        // compensation is a separate, independently confirmed step; a ledger
        // failure leaves the intent PENDING for the sweep.
        try {
            for (AfterSaleRepository.CouponCompensationIntent intent
                    : requests.pendingCouponCompensationsFor(settled.requestId())) {
                processCouponCompensation(intent);
            }
        } catch (RuntimeException ignored) {
            // The refund has already committed as SUCCEEDED; any intent left
            // PENDING is picked up by the scheduled sweep.
        }
    }

    /**
     * Records one compensation snapshot per coupon used on the checkout, in the
     * same transaction as the refund's success. The frozen rule and the
     * full-refund fact decide qualification; Core confirms independently.
     */
    private void recordCouponCompensationIntents(AfterSaleRepository.Request settled,
            PaidLinePort.Line line) {
        java.util.List<AfterSaleRepository.CheckoutCoupon> couponsOnCheckout =
                requests.checkoutCoupons(line.checkoutId());
        if (couponsOnCheckout.isEmpty()) {
            return;
        }
        boolean fullRefund = requests.checkoutFullyRefunded(line.checkoutId());
        for (AfterSaleRepository.CheckoutCoupon coupon : couponsOnCheckout) {
            requests.recordCouponCompensation(settled.requestId(), line.checkoutId(),
                    coupon.couponId(), coupon.frozenCompensable(), fullRefund, "PENDING", null,
                    null);
        }
    }

    /**
     * Retries pending coupon compensation intents. Called by the background
     * sweep and safe to call repeatedly: the ledger deduplicates by refund and
     * coupon.
     *
     * @return how many intents reached a confirmed outcome
     */
    public int compensatePendingCoupons(int limit) {
        int processed = 0;
        for (AfterSaleRepository.CouponCompensationIntent intent
                : requests.pendingCouponCompensations(limit)) {
            processCouponCompensation(intent);
            processed++;
        }
        return processed;
    }

    private void processCouponCompensation(AfterSaleRepository.CouponCompensationIntent intent) {
        boolean replacementAllowed = intent.frozenCompensable() && intent.fullRefund();
        try {
            long replacementId = coupons.compensateRefund(intent.refundId(),
                    "coupon-compensation:" + intent.refundId(), intent.couponId(),
                    replacementAllowed);
            if (replacementId > 0) {
                requests.updateCouponCompensation(intent.refundId(), intent.couponId(),
                        "ISSUED", replacementId, null);
            } else {
                requests.updateCouponCompensation(intent.refundId(), intent.couponId(),
                        "NOT_ALLOWED", null, null);
            }
        } catch (RuntimeException failure) {
            String detail = failure.getMessage() == null ? failure.getClass().getSimpleName()
                    : failure.getMessage();
            if (detail.length() > 255) {
                detail = detail.substring(0, 255);
            }
            requests.updateCouponCompensation(intent.refundId(), intent.couponId(), "PENDING",
                    null, detail);
        }
    }
}
