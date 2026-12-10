package com.frostloom.market.trade.fulfillment;

import billing.v1.Billing.CancelSubscriptionReply;
import billing.v1.Billing.CancelSubscriptionRequest;
import billing.v1.Billing.CreditReply;
import billing.v1.Billing.CreditRequest;
import billing.v1.Billing.RefundReply;
import billing.v1.Billing.RefundRequest;
import billing.v1.BillingServiceGrpc;
import billing.v1.Billing.ActivateSubscriptionReply;
import billing.v1.Billing.ActivateSubscriptionRequest;
import io.grpc.ManagedChannel;
import io.grpc.Status;
import io.grpc.StatusRuntimeException;
import java.util.concurrent.TimeUnit;

/**
 * Billing over gRPC.
 *
 * <p>Java never writes Billing's tables; this is the only way Trade learns
 * whether a grant happened, and Billing's own unique key is what makes a replay
 * safe. The distinction that matters here is between a refusal and an unknown
 * outcome: a {@code NOT_FOUND} or {@code INVALID_ARGUMENT} is a definite answer,
 * while a deadline, an unavailable service or a lost connection may mean the
 * grant committed before the response did. Only the latter becomes
 * {@link ExternalOutcomeUnknownException}, because treating it as a failure is
 * exactly how a buyer gets credited twice.
 *
 * <p>{@code ref_type} is the reference's prefix and {@code ref_id} the rest, so
 * the bytes Billing keys on are the bytes {@link FulfillmentRef#encode()}
 * produced — the same string an audit reader can grep for.
 */
public final class GrpcBillingClient implements BillingPort, AutoCloseable {

    private static final long DEFAULT_TIMEOUT_SECONDS = 5;

    private final BillingServiceGrpc.BillingServiceBlockingStub stub;
    private final ManagedChannel channel;
    private final long timeoutSeconds;

    public GrpcBillingClient(ManagedChannel channel) {
        this(channel, DEFAULT_TIMEOUT_SECONDS);
    }

    public GrpcBillingClient(ManagedChannel channel, long timeoutSeconds) {
        this.channel = channel;
        this.stub = BillingServiceGrpc.newBlockingStub(channel);
        this.timeoutSeconds = timeoutSeconds;
    }

    @Override
    public CreditOutcome credit(long tenantId, long amountCents, FulfillmentRef ref) {
        CreditRequest request = CreditRequest.newBuilder()
                .setTenantId(tenantId)
                .setAmountCent(amountCents)
                .setRefType(refType(ref))
                .setRefId(refId(ref))
                .build();
        CreditReply reply;
        try {
            reply = stub.withDeadlineAfter(timeoutSeconds, TimeUnit.SECONDS).credit(request);
        } catch (StatusRuntimeException failure) {
            throw translate("credit", ref, failure);
        }
        return new CreditOutcome(reply.getBalanceCent(), reply.getCreated());
    }

    @Override
    public SubscriptionOutcome activateSubscription(long tenantId, long planId, FulfillmentRef ref) {
        ActivateSubscriptionRequest request = ActivateSubscriptionRequest.newBuilder()
                .setTenantId(tenantId)
                .setPlanId(planId)
                .setRef(ref.encode())
                .build();
        ActivateSubscriptionReply reply;
        try {
            reply = stub.withDeadlineAfter(timeoutSeconds, TimeUnit.SECONDS).activateSubscription(request);
        } catch (StatusRuntimeException failure) {
            throw translate("activate subscription", ref, failure);
        }
        return new SubscriptionOutcome(reply.getActivated(), reply.getIsRenewal());
    }

    @Override
    public RefundOutcome refund(long tenantId, long amountCents, String refundRef) {
        RefundRequest request = RefundRequest.newBuilder()
                .setTenantId(tenantId)
                .setAmountCent(amountCents)
                .setRef(refundRef)
                .build();
        RefundReply reply;
        try {
            reply = stub.withDeadlineAfter(timeoutSeconds, TimeUnit.SECONDS).refund(request);
        } catch (StatusRuntimeException failure) {
            // A reversal's unknown outcome is the same hazard as a grant's: it
            // must not be reported as "nothing came back".
            throw new ExternalOutcomeUnknownException("billing refund " + refundRef
                    + " has an unknown outcome: " + failure.getStatus().getCode());
        }
        return new RefundOutcome(reply.getRefundedCent());
    }

    @Override
    public CancellationOutcome cancelSubscription(long tenantId, String cancelRef) {
        CancelSubscriptionRequest request = CancelSubscriptionRequest.newBuilder()
                .setTenantId(tenantId)
                .setRef(cancelRef)
                .build();
        CancelSubscriptionReply reply;
        try {
            reply = stub.withDeadlineAfter(timeoutSeconds, TimeUnit.SECONDS).cancelSubscription(request);
        } catch (StatusRuntimeException failure) {
            // A cancellation of an already-cancelled subscription converges,
            // so NOT_FOUND is the one definite answer that means "there is
            // nothing to cancel" rather than a refusal to act. Everything else
            // keeps the refund/reversal rule: an ambiguous outcome must not be
            // reported as a no-op, because the cash has not moved yet and the
            // caller has to know whether it may.
            if (failure.getStatus().getCode() == Status.Code.NOT_FOUND) {
                return new CancellationOutcome(false);
            }
            throw translateCancellation(cancelRef, failure);
        }
        return new CancellationOutcome(reply.getCancelled());
    }

    @Override
    public void close() {
        channel.shutdownNow();
    }

    /** Billing's {@code ref_type} is the prefix; {@code ref_id} is the rest. */
    private static String refType(FulfillmentRef ref) {
        String encoded = ref.encode();
        return encoded.substring(0, encoded.indexOf(':'));
    }

    private static String refId(FulfillmentRef ref) {
        String encoded = ref.encode();
        return encoded.substring(encoded.indexOf(':') + 1);
    }

    /**
     * A definite refusal stays a definite refusal; anything else is unknown.
     *
     * <p>The gRPC status is what separates them. {@code INVALID_ARGUMENT},
     * {@code NOT_FOUND}, {@code FAILED_PRECONDITION} and {@code PERMISSION_DENIED}
     * are answers the server produced deliberately. A deadline, an unavailable
     * service or an internal error could all have happened after the ledger
     * committed, so they must be retried with the same reference.
     */
    private static RuntimeException translate(String operation, FulfillmentRef ref, StatusRuntimeException failure) {
        return switch (failure.getStatus().getCode()) {
            case INVALID_ARGUMENT, NOT_FOUND, FAILED_PRECONDITION, PERMISSION_DENIED, ALREADY_EXISTS ->
                    new BillingRefusalException("billing " + operation + " refused " + ref.encode()
                            + ": " + failure.getStatus().getDescription(), failure);
            default -> new ExternalOutcomeUnknownException("billing " + operation + " for " + ref.encode()
                    + " has an unknown outcome: " + failure.getStatus().getCode());
        };
    }

    /**
     * The same split for a cancellation, which has no {@link FulfillmentRef}.
     *
     * <p>{@code NOT_FOUND} is handled by the caller as "nothing to cancel".
     * {@code ABORTED} is Billing's explicit "the subscription moved under you,
     * try again": a definite answer, not an unknown outcome, and treating it
     * as unknown would tell the caller that cash might have moved when a
     * cancellation never moves cash. The rest keep the refund rule.
     */
    static RuntimeException translateCancellation(String cancelRef, StatusRuntimeException failure) {
        return switch (failure.getStatus().getCode()) {
            case INVALID_ARGUMENT, FAILED_PRECONDITION, PERMISSION_DENIED, ABORTED ->
                    new BillingRefusalException("billing cancel refused " + cancelRef
                            + ": " + failure.getStatus().getDescription(), failure);
            default -> new ExternalOutcomeUnknownException("billing cancel " + cancelRef
                    + " has an unknown outcome: " + failure.getStatus().getCode());
        };
    }
}
