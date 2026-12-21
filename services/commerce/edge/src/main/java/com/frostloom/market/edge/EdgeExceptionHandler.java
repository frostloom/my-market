package com.frostloom.market.edge;

import com.frostloom.market.account.WorkspaceAuthorityUnavailableException;
import com.frostloom.market.edge.media.MediaTooLargeException;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import java.util.NoSuchElementException;
import org.springframework.dao.DataIntegrityViolationException;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.HttpMediaTypeNotSupportedException;
import org.springframework.web.HttpRequestMethodNotSupportedException;
import org.springframework.web.servlet.resource.NoResourceFoundException;
import org.springframework.http.converter.HttpMessageNotReadableException;
import org.springframework.web.bind.MissingServletRequestParameterException;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.annotation.RestControllerAdvice;
import org.springframework.web.method.annotation.MethodArgumentTypeMismatchException;
import org.springframework.web.multipart.MaxUploadSizeExceededException;

/**
 * Turns the domain's typed refusals into HTTP for the merchant endpoints.
 *
 * <p>Without this, every refusal the services raise leaves as a 500 with a
 * stack trace in the body: the client cannot tell a permission failure from a
 * database outage, and the app shows "Internal Server Error" for a stale screen
 * that only needs a reload. The shape is the one the frontends already parse
 * ({@code {"error":{"code":…,"message":…}}}) — the same shape the trade service
 * returns, so one client helper reads both.
 *
 * <p>The mapping is the domain's, not Spring's: a forbidden actor is a 403, a
 * state someone else moved is a 409, and a bad argument is a 400.
 */
@RestControllerAdvice
public class EdgeExceptionHandler {

    /** The error body every refusal carries. */
    public record ErrorBody(Error error) {

        /** The code and the human-readable message. */
        public record Error(String code, String message) {
        }
    }

    private static ResponseEntity<ErrorBody> error(HttpStatus status, String code, String message) {
        return ResponseEntity.status(status).body(new ErrorBody(new ErrorBody.Error(code, message)));
    }

    /** The caller is authenticated but does not run the shop they named. */
    @ExceptionHandler(ForbiddenException.class)
    public ResponseEntity<ErrorBody> forbidden(ForbiddenException refusal) {
        return error(HttpStatus.FORBIDDEN, "FORBIDDEN", refusal.getMessage());
    }

    /** Another screen already moved the product or the price. */
    @ExceptionHandler(OptimisticLockException.class)
    public ResponseEntity<ErrorBody> stale(OptimisticLockException refusal) {
        return error(HttpStatus.CONFLICT, "STALE_STATE", refusal.getMessage());
    }

    /** A state the caller should not have reached; the request is out of order. */
    @ExceptionHandler(IllegalStateException.class)
    public ResponseEntity<ErrorBody> illegalState(IllegalStateException refusal) {
        return error(HttpStatus.CONFLICT, "ILLEGAL_STATE", refusal.getMessage());
    }

    /** The caller's request is malformed: a blank name, an unknown decision. */
    @ExceptionHandler(IllegalArgumentException.class)
    public ResponseEntity<ErrorBody> badRequest(IllegalArgumentException refusal) {
        return error(HttpStatus.BAD_REQUEST, "BAD_REQUEST", refusal.getMessage());
    }

    /** A query or path parameter is not the declared type. */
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

    /** A malformed JSON request body stays inside the Java error envelope. */
    @ExceptionHandler(HttpMessageNotReadableException.class)
    public ResponseEntity<ErrorBody> unreadableBody(HttpMessageNotReadableException unreadable) {
        return error(HttpStatus.BAD_REQUEST, "BAD_REQUEST", "malformed request body");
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

    /** An upload larger than the transport or media limit answers 413. */
    @ExceptionHandler(MaxUploadSizeExceededException.class)
    public ResponseEntity<ErrorBody> uploadTooLarge(MaxUploadSizeExceededException refused) {
        return error(HttpStatus.PAYLOAD_TOO_LARGE, "PAYLOAD_TOO_LARGE", "uploaded file is too large");
    }

    /** A media upload above the 2 MiB product limit answers 413 in the Java envelope. */
    @ExceptionHandler(MediaTooLargeException.class)
    public ResponseEntity<ErrorBody> mediaTooLarge(MediaTooLargeException refused) {
        return error(HttpStatus.PAYLOAD_TOO_LARGE, "PAYLOAD_TOO_LARGE", refused.getMessage());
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

    /** A missing resource: an unknown product or application. */
    @ExceptionHandler(NoSuchElementException.class)
    public ResponseEntity<ErrorBody> missing(NoSuchElementException refusal) {
        return error(HttpStatus.NOT_FOUND, "NOT_FOUND", refusal.getMessage());
    }

    /** Billing's workspace authority could not confirm the caller's membership. */
    @ExceptionHandler(WorkspaceAuthorityUnavailableException.class)
    public ResponseEntity<ErrorBody> workspaceAuthorityUnavailable(
            WorkspaceAuthorityUnavailableException unavailable) {
        return error(HttpStatus.SERVICE_UNAVAILABLE, "WORKSPACE_AUTHORITY_UNAVAILABLE",
                unavailable.getMessage());
    }
}
