package com.frostloom.market.trade.web;

import com.frostloom.market.account.WorkspaceAuthorityUnavailableException;
import com.frostloom.market.trade.aftersale.ChannelRefusalException;
import com.frostloom.market.trade.checkout.CouponRejectedException;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.checkout.PreviewStaleException;
import com.frostloom.market.trade.inventory.InsufficientStockException;
import com.frostloom.market.trade.inventory.OptimisticLockException;
import com.frostloom.market.trade.fulfillment.BillingRefusalException;
import com.frostloom.market.trade.fulfillment.ExternalOutcomeUnknownException;
import com.frostloom.market.trade.payment.AmountMismatchException;
import com.frostloom.market.trade.payment.ForbiddenCheckoutException;
import com.frostloom.market.trade.payment.InvalidCallbackSignatureException;
import com.frostloom.market.trade.payment.PaymentChannelRefusalException;
import com.frostloom.market.trade.payment.StaleLeaseException;
import com.frostloom.market.trade.payment.StaleQuoteException;
import java.util.NoSuchElementException;
import org.springframework.dao.DataIntegrityViolationException;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.HttpMediaTypeNotSupportedException;
import org.springframework.web.HttpRequestMethodNotSupportedException;
import org.springframework.web.servlet.resource.NoResourceFoundException;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.MissingServletRequestParameterException;
import org.springframework.web.bind.annotation.RestControllerAdvice;
import org.springframework.web.method.annotation.MethodArgumentTypeMismatchException;
import org.springframework.http.converter.HttpMessageNotReadableException;

/**
 * Turns the domain's typed refusals into HTTP.
 *
 * <p>The mapping is part of the wire contract the two frontends read: a stale
 * preview or a moved price is a 409 the page can explain and re-preview, an
 * ownership failure is a 403, and a bad argument is a 400. The body is always
 * {@code {"error":{"code":…,"message":…}}} — the clients parse
 * {@code error.message} and fall back to the status line when it is missing.
 *
 * <p>Every message is the domain's own. A refusal that says "the price changed"
 * is what the buyer needs to see; a generic "conflict" would make them retry
 * the same stale preview.
 */
@RestControllerAdvice
public class TradeExceptionHandler {

    /** The error body every refusal carries. */
    public record ErrorBody(Error error) {

        /** The code and the human-readable message. */
        public record Error(String code, String message) {
        }
    }

    private static ResponseEntity<ErrorBody> error(HttpStatus status, String code, String message) {
        return ResponseEntity.status(status).body(new ErrorBody(new ErrorBody.Error(code, message)));
    }

    /** A preview, a price or a cart that moved under the buyer. */
    @ExceptionHandler(PreviewStaleException.class)
    public ResponseEntity<ErrorBody> stale(PreviewStaleException refusal) {
        return error(HttpStatus.CONFLICT, "PREVIEW_STALE", refusal.getMessage());
    }

    /** The caller is authenticated but not allowed to act on this resource. */
    @ExceptionHandler(ForbiddenException.class)
    public ResponseEntity<ErrorBody> forbidden(ForbiddenException refusal) {
        return error(HttpStatus.FORBIDDEN, "FORBIDDEN", refusal.getMessage());
    }

    /**
     * A core-domain refusal, raised by the review and merchant services.
     *
     * <p>The same status as the trade-local one and the same body: the two
     * types exist because the domains live in different modules, not because
     * the wire should tell them apart. Without this handler a merchant who is
     * not a member of the review's shop would get a 500 — the page would show
     * "something went wrong" for a decision the server made deliberately.
     */
    @ExceptionHandler(com.frostloom.market.merchant.ForbiddenException.class)
    public ResponseEntity<ErrorBody> coreForbidden(
            com.frostloom.market.merchant.ForbiddenException refusal) {
        return error(HttpStatus.FORBIDDEN, "FORBIDDEN", refusal.getMessage());
    }

    /**
     * A core-domain stale write: the review moved since the caller read it.
     *
     * <p>409, like the trade-local {@code OptimisticLockException}: the caller's
     * view is out of date and the recovery is to re-read, not to retry blindly.
     */
    @ExceptionHandler(com.frostloom.market.merchant.OptimisticLockException.class)
    public ResponseEntity<ErrorBody> coreStale(
            com.frostloom.market.merchant.OptimisticLockException refusal) {
        return error(HttpStatus.CONFLICT, "CONFLICT", refusal.getMessage());
    }

    /** A payment opened for a checkout the caller does not own. */
    @ExceptionHandler(ForbiddenCheckoutException.class)
    public ResponseEntity<ErrorBody> forbiddenCheckout(ForbiddenCheckoutException refusal) {
        return error(HttpStatus.FORBIDDEN, "FORBIDDEN_CHECKOUT", refusal.getMessage());
    }

    /**
     * A state conflict: stock gone, a quote or lease superseded, an amount that
     * does not match, a channel refusal. The client retries with fresh state.
     */
    @ExceptionHandler({InsufficientStockException.class, StaleQuoteException.class,
        OptimisticLockException.class, AmountMismatchException.class,
        StaleLeaseException.class, ChannelRefusalException.class,
        PaymentChannelRefusalException.class})
    public ResponseEntity<ErrorBody> conflict(RuntimeException refusal) {
        return error(HttpStatus.CONFLICT, "CONFLICT", refusal.getMessage());
    }

    /**
     * A coupon the ledger refused: not the buyer's, already spent, expired.
     *
     * <p>409 with its own code, not 403 and not 500. The coupon exists and the
     * request was understood; it is the buyer's basket that must change, and the
     * page's recovery is to drop that coupon and preview again.
     */
    @ExceptionHandler(CouponRejectedException.class)
    public ResponseEntity<ErrorBody> couponRejected(CouponRejectedException refusal) {
        return error(HttpStatus.CONFLICT, "COUPON_REJECTED", refusal.getMessage());
    }

    /** Billing's workspace authority could not confirm the buyer's membership. */
    @ExceptionHandler(WorkspaceAuthorityUnavailableException.class)
    public ResponseEntity<ErrorBody> workspaceAuthorityUnavailable(
            WorkspaceAuthorityUnavailableException unavailable) {
        return error(HttpStatus.SERVICE_UNAVAILABLE, "WORKSPACE_AUTHORITY_UNAVAILABLE",
                unavailable.getMessage());
    }

    /** The caller's request is malformed: a blank reason, a negative quantity. */
    @ExceptionHandler(IllegalArgumentException.class)
    public ResponseEntity<ErrorBody> badRequest(IllegalArgumentException refusal) {
        return error(HttpStatus.BAD_REQUEST, "BAD_REQUEST", refusal.getMessage());
    }

    /** A query or path parameter is not the declared type, e.g. shopId=abc. */
    @ExceptionHandler(MethodArgumentTypeMismatchException.class)
    public ResponseEntity<ErrorBody> typeMismatch(MethodArgumentTypeMismatchException mismatch) {
        return error(HttpStatus.BAD_REQUEST, "BAD_REQUEST",
                "invalid " + mismatch.getName() + ": " + mismatch.getValue());
    }

    /** A required query parameter is absent. */
    @ExceptionHandler(MissingServletRequestParameterException.class)
    public ResponseEntity<ErrorBody> missingParameter(MissingServletRequestParameterException missing) {
        return error(HttpStatus.BAD_REQUEST, "BAD_REQUEST",
                "missing parameter: " + missing.getParameterName());
    }

    /** A malformed or unreadable JSON request body stays inside the Java error envelope. */
    @ExceptionHandler(HttpMessageNotReadableException.class)
    public ResponseEntity<ErrorBody> unreadableBody(HttpMessageNotReadableException unreadable) {
        return error(HttpStatus.BAD_REQUEST, "BAD_REQUEST", "malformed request body");
    }

    /** A state the caller should not have reached; the request is out of order. */
    @ExceptionHandler(IllegalStateException.class)
    public ResponseEntity<ErrorBody> illegalState(IllegalStateException refusal) {
        return error(HttpStatus.CONFLICT, "ILLEGAL_STATE", refusal.getMessage());
    }

    /** A missing resource: an unknown order or after-sale request. */
    @ExceptionHandler(NoSuchElementException.class)
    public ResponseEntity<ErrorBody> missing(NoSuchElementException refusal) {
        return error(HttpStatus.NOT_FOUND, "NOT_FOUND", refusal.getMessage());
    }

    /**
     * The provider's callback failed signature verification.
     *
     * <p>401, not 400: the request is well-formed but carries no valid
     * credential. The callback is the one anonymous business path, so this
     * refusal is the whole fence around it.
     */
    @ExceptionHandler(InvalidCallbackSignatureException.class)
    public ResponseEntity<ErrorBody> badSignature(InvalidCallbackSignatureException refusal) {
        return error(HttpStatus.UNAUTHORIZED, "INVALID_CALLBACK_SIGNATURE", refusal.getMessage());
    }

    /** Billing refused an entitlement grant/reversal; the client must not retry blindly. */
    @ExceptionHandler(BillingRefusalException.class)
    public ResponseEntity<ErrorBody> billingRefusal(BillingRefusalException refusal) {
        return error(HttpStatus.CONFLICT, "BILLING_REFUSAL", refusal.getMessage());
    }

    /** A method the route does not accept stays inside the Java error envelope. */
    @ExceptionHandler(HttpRequestMethodNotSupportedException.class)
    public ResponseEntity<ErrorBody> methodNotSupported(HttpRequestMethodNotSupportedException refused) {
        return error(HttpStatus.METHOD_NOT_ALLOWED, "METHOD_NOT_ALLOWED", refused.getMessage());
    }

    /** An unsupported request media type stays inside the Java error envelope. */
    @ExceptionHandler(HttpMediaTypeNotSupportedException.class)
    public ResponseEntity<ErrorBody> mediaTypeNotSupported(HttpMediaTypeNotSupportedException refused) {
        return error(HttpStatus.UNSUPPORTED_MEDIA_TYPE, "UNSUPPORTED_MEDIA_TYPE", refused.getMessage());
    }

    /** An unknown path answers the Java 404 envelope rather than Spring's default body. */
    @ExceptionHandler(NoResourceFoundException.class)
    public ResponseEntity<ErrorBody> noResource(NoResourceFoundException missing) {
        return error(HttpStatus.NOT_FOUND, "NOT_FOUND", "not found");
    }

    /** A duplicate key or constraint conflict answers 409 without leaking SQL detail. */
    @ExceptionHandler(DataIntegrityViolationException.class)
    public ResponseEntity<ErrorBody> dataConflict(DataIntegrityViolationException conflict) {
        return error(HttpStatus.CONFLICT, "CONFLICT", "request conflicts with stored state");
    }

    /**
     * An external channel call timed out or returned an unknown outcome.
     *
     * <p>502, not 500: the platform is healthy and the provider's answer is
     * what is missing. The attempt stays retryable under its original reference.
     */
    @ExceptionHandler(ExternalOutcomeUnknownException.class)
    public ResponseEntity<ErrorBody> externalUnknown(ExternalOutcomeUnknownException unknown) {
        return error(HttpStatus.BAD_GATEWAY, "EXTERNAL_OUTCOME_UNKNOWN", unknown.getMessage());
    }
}
