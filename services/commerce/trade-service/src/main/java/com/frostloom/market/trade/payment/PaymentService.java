package com.frostloom.market.trade.payment;

import com.frostloom.market.catalog.Money;
import com.frostloom.market.trade.checkout.CouponPort;
import com.frostloom.market.trade.analytics.TradeFactRecorder;
import com.frostloom.market.trade.checkout.CouponSettlement;
import com.frostloom.market.trade.messaging.outbox.OutboxEvent;
import com.frostloom.market.trade.messaging.outbox.OutboxPublisher;
import java.time.Clock;
import java.time.Duration;

/**
 * Payment, the outbox and order deadlines.
 *
 * <p>The rules here exist because a provider callback is the one input the
 * system does not control. A provider retries, a buyer retries, a worker
 * crashes between taking money and recording it — each of those has a state it
 * must land in, and none of them may be settled by "the message arrived".
 *
 * <ul>
 *   <li>A callback settles once. The attempt's own status is the deduplicator,
 *       so a replayed success is a no-op rather than a second charge.
 *   <li>A callback's amount is not trusted. It must equal what the buyer agreed
 *       to, or it is refused before anything moves.
 *   <li>A payment is against a quote version, and an older quote is refused:
 *       otherwise a buyer could pay yesterday's price for today's checkout.
 *   <li>A success after the deadline closed the order is recorded as
 *       {@code PAID_AFTER_CLOSE} and enqueues a refund. The money was taken; the
 *       order stays closed; the only honest outcome is both facts.
 *   <li>A deadline closes only an unpaid order. The delayed message is a
 *       wake-up; the row's status is what decides, so a paid order is left
 *       alone even when a stale message arrives.
 *   <li>A superseded lease cannot act. Two workers can wake for one task after
 *       a crash; the generation makes exactly one of them the actor.
 * </ul>
 */
public final class PaymentService {

    /** How long a buyer has to pay before the order closes. */
    public static final Duration PAYMENT_WINDOW = Duration.ofMinutes(15);

    /** Attempts a poison deadline gets before it is isolated for a human. */
    public static final int MAX_DEADLINE_ATTEMPTS = 5;

    private final PaymentRepository payments;
    private final CheckoutPort checkouts;
    private final OutboxRepository outbox;
    private final DeadlineTaskRepository deadlines;
    private final TransactionRunner transactions;
    private final Clock clock;
    private final CouponSettlement coupons;
    private final PaymentChannel channel;
    private final TradeFactRecorder facts;

    /** A service whose orders carry no coupons. */
    public PaymentService(PaymentRepository payments, CheckoutPort checkouts, OutboxRepository outbox,
            DeadlineTaskRepository deadlines, TransactionRunner transactions, Clock clock) {
        this(payments, checkouts, outbox, deadlines, transactions, clock,
                new CouponSettlement(CouponPort.none()));
    }

    public PaymentService(PaymentRepository payments, CheckoutPort checkouts, OutboxRepository outbox,
            DeadlineTaskRepository deadlines, TransactionRunner transactions, Clock clock,
            CouponSettlement coupons) {
        this(payments, checkouts, outbox, deadlines, transactions, clock, coupons,
                PaymentChannel.none());
    }

    public PaymentService(PaymentRepository payments, CheckoutPort checkouts, OutboxRepository outbox,
            DeadlineTaskRepository deadlines, TransactionRunner transactions, Clock clock,
            CouponSettlement coupons, PaymentChannel channel) {
        this(payments, checkouts, outbox, deadlines, transactions, clock, coupons, channel,
                TradeFactRecorder.none());
    }

    public PaymentService(PaymentRepository payments, CheckoutPort checkouts, OutboxRepository outbox,
            DeadlineTaskRepository deadlines, TransactionRunner transactions, Clock clock,
            CouponSettlement coupons, PaymentChannel channel, TradeFactRecorder facts) {
        this.payments = payments;
        this.checkouts = checkouts;
        this.outbox = outbox;
        this.deadlines = deadlines;
        this.transactions = transactions;
        this.clock = clock;
        this.coupons = coupons;
        this.channel = channel;
        this.facts = facts;
    }

    /**
     * Opens (or replays) the payment attempt for a checkout.
     *
     * <p>The idempotency key is checked first: a double-clicked "pay" button
     * must return the attempt it already opened, not open a second one that
     * could also settle.
     */
    public long beginPayment(long checkoutId, String subjectId, Money confirmedAmount, long quoteVersion,
            String idemKey) {
        if (idemKey == null || idemKey.isBlank()) {
            throw new IllegalArgumentException("a payment command needs an idempotency key");
        }
        var existing = payments.findByIdemKey(subjectId, idemKey);
        if (existing.isPresent()) {
            return existing.get().tradeId();
        }
        // The checkout id is not a secret. A subject may only open a payment
        // for a checkout that is theirs, or any authenticated user could settle
        // someone else's order and pick its fulfilment target.
        if (!subjectId.equals(checkouts.ownerSubjectId(checkoutId))) {
            throw new ForbiddenCheckoutException("checkout " + checkoutId + " does not belong to "
                    + subjectId);
        }
        if (!"PENDING_PAYMENT".equals(checkouts.checkoutStatus(checkoutId))) {
            throw new StaleQuoteException("checkout " + checkoutId + " is no longer awaiting payment");
        }
        if (checkouts.quoteVersion(checkoutId) != quoteVersion) {
            throw new StaleQuoteException("quote version " + quoteVersion + " is stale for checkout "
                    + checkoutId);
        }
        if (checkouts.payableCents(checkoutId) != confirmedAmount.cents()) {
            throw new StaleQuoteException("amount " + confirmedAmount.cents() + " does not match the quote");
        }
        PaymentAttempt stored = payments.save(new PaymentAttempt(0, checkoutId, subjectId,
                confirmedAmount.cents(), quoteVersion, null, "PENDING", 0), subjectId, idemKey);
        deadlines.create(checkoutId, clock.instant().plus(PAYMENT_WINDOW));
        return stored.tradeId();
    }

    /**
     * Opens (or replays) a payment and obtains the provider instruction from
     * the configured channel.
     *
     * <p>A replay reuses the stored attempt's amount and the same payment
     * reference, so the provider converges on the first payment instead of
     * creating another. An attempt that already reached a terminal state is not
     * sent to the channel again.
     */
    public StartedPayment beginPaymentWithChannel(long checkoutId, String subjectId,
            Money confirmedAmount, long quoteVersion, String idemKey) {
        long tradeId = beginPayment(checkoutId, subjectId, confirmedAmount, quoteVersion, idemKey);
        PaymentAttempt attempt = payments.findAttempt(tradeId)
                .orElseThrow(() -> new IllegalStateException(
                        "payment attempt " + tradeId + " disappeared"));
        PaymentChannel.Instruction instruction = "PENDING".equals(attempt.status())
                ? channel.create(tradeId, attempt.amountCents(), paymentRef(tradeId))
                : PaymentChannel.Instruction.none();
        return new StartedPayment(tradeId, attempt.amountCents(), instruction);
    }

    /** Stable idempotency reference for a payment attempt's provider request. */
    public static String paymentRef(long tradeId) {
        return "payment:" + tradeId;
    }

    /** An opened attempt and the provider instruction the buyer completes it with. */
    public record StartedPayment(long tradeId, long amountCents,
            PaymentChannel.Instruction instruction) {
    }

    /**
     * Cancels an unpaid order on the buyer's request.
     *
     * <p>The close, the stock release and the coupon release commit together,
     * exactly as they do on the deadline path. A late success callback after
     * the close is recorded and hands the buyer a refund instead of reviving
     * the order. Cancelling an already closed order is a no-op; a paid order
     * cannot be cancelled here.
     */
    public void cancelUnpaid(long checkoutId, String subjectId) {
        String owner = checkouts.ownerSubjectId(checkoutId);
        if (owner == null) {
            throw new java.util.NoSuchElementException("no order " + checkoutId);
        }
        if (!owner.equals(subjectId)) {
            throw new ForbiddenCheckoutException("order " + checkoutId + " does not belong to "
                    + subjectId);
        }
        String status = checkouts.checkoutStatus(checkoutId);
        if ("CLOSED".equals(status)) {
            return;
        }
        if (!"PENDING_PAYMENT".equals(status) && !"PAYMENT_CHECKING".equals(status)) {
            throw new IllegalStateException("order " + checkoutId + " is " + status
                    + "; only an unpaid order can be cancelled");
        }
        transactions.inTransaction(() -> {
            checkouts.markClosed(checkoutId);
            checkouts.releaseStock(checkoutId);
            coupons.onClosed(checkoutId, checkouts.confirmOperation(checkoutId));
        });
    }

    /**
     * Applies a provider callback.
     *
     * <p>Settlement and the checkout's paid state are written together: a
     * settlement without the paid state would leave the order open to the
     * deadline, and a paid checkout without the settlement would ship an order
     * nobody paid for.
     *
     * <p>Scheduling is not part of that transaction. It runs after the
     * settlement commits, and its failure does not undo the payment: the money
     * was taken, and the durable {@code FULFILLMENT_DUE} event is what retries
     * the task. Rolling the settlement back on a scheduling failure would
     * leave the buyer charged and the order PENDING_PAYMENT, so the deadline
     * would then close an order that was in fact paid.
     */
    public void handleCallback(String provider, long tradeId, Money amount, String status) {
        PaymentAttempt attempt = payments.findAttempt(tradeId)
                .orElseThrow(() -> new IllegalArgumentException("no payment attempt " + tradeId));
        if (attempt.amountCents() != amount.cents()) {
            throw new AmountMismatchException("callback claims " + amount.cents() + " for a payment of "
                    + attempt.amountCents());
        }
        if (!"SUCCESS".equals(status)) {
            // SUCCEEDED is terminal. A failure reported after the money was
            // taken is a contradiction to isolate, not a state to write over.
            if (!"SUCCEEDED".equals(attempt.status())) {
                payments.save(attempt.withStatus("FAILED"), attempt.subjectId(), null);
            }
            return;
        }
        // The attempt's own status is the deduplicator: a replayed success must
        // not settle twice or enqueue a second fulfilment task. SUCCEEDED is
        // terminal, so a duplicate success after a close is also a no-op — the
        // refund intent was created once, by the callback that first saw the
        // close.
        if ("SUCCEEDED".equals(attempt.status())) {
            return;
        }
        PaymentAttempt settled = attempt.withStatus("SUCCEEDED").withProvider(provider);
        boolean[] paid = new boolean[1];
        transactions.inTransaction(() -> {
            payments.save(settled, attempt.subjectId(), null);
            if ("CLOSED".equals(checkouts.checkoutStatus(attempt.checkoutId()))) {
                // The deadline already closed the order. The money was taken,
                // so record the success and hand the buyer a refund; never
                // reopen and never fulfil.
                outbox.enqueue(OutboxPublisher.refundRequired(tradeId));
                facts.paymentSucceeded(attempt.checkoutId(), tradeId, attempt.subjectId(),
                        attempt.amountCents(), "RMB", false, clock.instant());
                return;
            }
            checkouts.markPaid(attempt.checkoutId());
            // The sale is the stock move: the checkout's holds become sold in
            // the settlement's own transaction, or a paid order would hold its
            // units forever.
            checkouts.commitStock(attempt.checkoutId());
            // The coupons were locked under the buyer's confirm command; paying
            // redeems them under the same one. Redeeming in the settlement's
            // transaction means a rolled-back settlement leaves them locked for
            // the retry, not spent for an order that does not exist.
            coupons.onPaid(attempt.checkoutId(), checkouts.confirmOperation(attempt.checkoutId()));
            outbox.enqueue(OutboxPublisher.fulfilmentDue(tradeId));
            facts.paymentSucceeded(attempt.checkoutId(), tradeId, attempt.subjectId(),
                    attempt.amountCents(), "RMB", true, clock.instant());
            paid[0] = true;
        });
        if (paid[0]) {
            // The settlement is committed; scheduling is the retryable
            // follow-up the durable event above already covers.
            try {
                checkouts.scheduleFulfillment(attempt.checkoutId());
            } catch (RuntimeException schedulingFailed) {
                // Left for the fulfilment relay to retry; the payment stands.
            }
        }
    }

    /**
     * Acts on a deadline wake-up.
     *
     * <p>The message is not the decision. The lease generation says whether
     * this worker may act at all, and the checkout's status says whether there
     * is anything left to close.
     */
    public void processDeadline(long taskId, long generation) {
        DeadlineTaskRepository.Task task = deadlines.findTask(taskId)
                .orElseThrow(() -> new IllegalArgumentException("no deadline task " + taskId));
        if (task.generation() != generation) {
            throw new StaleLeaseException("task " + taskId + " generation " + generation
                    + " was superseded by " + task.generation());
        }
        if ("DONE".equals(task.status()) || "FAILED".equals(task.status())) {
            return;
        }
        if (task.poisoned()) {
            int attempts = task.attempts() + 1;
            String status = attempts >= MAX_DEADLINE_ATTEMPTS ? "FAILED" : task.status();
            deadlines.save(task.withStatus(status, attempts));
            throw new IllegalStateException("deadline task " + taskId + " keeps failing (attempt "
                    + attempts + ")");
        }
        String checkoutStatus = checkouts.checkoutStatus(task.checkoutId());
        if ("PENDING_PAYMENT".equals(checkoutStatus)) {
            checkouts.markClosed(task.checkoutId());
            // Nothing was sold, so the hold goes back to available. It commits
            // with the close: a closed order with a live hold is stock that can
            // never be bought again.
            checkouts.releaseStock(task.checkoutId());
            // The coupons were only locked; an order that never paid must give
            // them back, under the confirm command that locked them.
            coupons.onClosed(task.checkoutId(), checkouts.confirmOperation(task.checkoutId()));
        }
        // A paid or already-closed order still finishes the task: there is
        // nothing left for the deadline to do, and leaving it pending would
        // wake a worker forever.
        deadlines.save(task.withStatus("DONE", task.attempts()));
    }
}
