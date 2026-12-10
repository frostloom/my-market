package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertInstanceOf;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.grpc.Status;
import io.grpc.StatusRuntimeException;
import org.junit.jupiter.api.Test;

/**
 * The status a cancellation failure is mapped to decides what the caller does.
 *
 * <p>A refund cancels the renewal before it moves cash. If a failure is
 * reported as an unknown outcome, the caller has to assume the cancellation
 * may or may not have happened; if it is reported as a refusal, the caller
 * knows nothing changed. Getting that split wrong either strands a refund that
 * could have proceeded or lets cash move for a subscription that is still
 * renewing.
 */
class GrpcBillingClientCancellationTest {

    private static StatusRuntimeException failure(Status.Code code) {
        return Status.fromCode(code).withDescription("test").asRuntimeException();
    }

    @Test
    void aRefusalIsDefinite() {
        for (Status.Code code : new Status.Code[] {
                Status.Code.INVALID_ARGUMENT,
                Status.Code.FAILED_PRECONDITION,
                Status.Code.PERMISSION_DENIED }) {
            assertInstanceOf(BillingRefusalException.class,
                    GrpcBillingClient.translateCancellation("mall-refund:1", failure(code)),
                    code + " is Billing answering deliberately");
        }
    }

    /**
     * Fails if a status race is reported as unknown. Billing answers ABORTED
     * when the subscription row moved between the read and the write, and its
     * message says to retry: the cancellation did not happen, so the caller
     * may retry the same request rather than treating the outcome as lost.
     */
    @Test
    void anAbortedCancellationIsRetryableRatherThanUnknown() {
        assertInstanceOf(BillingRefusalException.class,
                GrpcBillingClient.translateCancellation("mall-refund:1", failure(Status.Code.ABORTED)),
                "ABORTED means the write did not land, so it is a refusal, not an unknown outcome");
    }

    @Test
    void aTransportFailureIsUnknown() {
        for (Status.Code code : new Status.Code[] {
                Status.Code.UNAVAILABLE,
                Status.Code.DEADLINE_EXCEEDED,
                Status.Code.INTERNAL }) {
            assertInstanceOf(ExternalOutcomeUnknownException.class,
                    GrpcBillingClient.translateCancellation("mall-refund:1", failure(code)),
                    code + " could have landed after Billing committed");
        }
    }

    /**
     * Fails if the refusal loses the reference. The operator reads this string
     * to find the request, so a message without the anchor is not actionable.
     */
    @Test
    void theRefusalCarriesTheReference() {
        RuntimeException refusal = GrpcBillingClient.translateCancellation("mall-refund:42",
                failure(Status.Code.INVALID_ARGUMENT));
        assertTrue(refusal.getMessage().contains("mall-refund:42"),
                "the message names the request the operator has to look at");
    }
}
