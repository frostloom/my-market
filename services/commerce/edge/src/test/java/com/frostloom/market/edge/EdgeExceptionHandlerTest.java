package com.frostloom.market.edge;

import static org.junit.jupiter.api.Assertions.assertEquals;

import com.frostloom.market.account.WorkspaceAuthorityUnavailableException;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import java.util.NoSuchElementException;
import org.junit.jupiter.api.Test;
import org.springframework.http.HttpStatus;

/**
 * The edge's refusals as the client reads them.
 *
 * <p>Each test names the production change that would make it fail: without a
 * handler, the exception leaves as a 500 and the client cannot tell a
 * permission failure from a crash.
 */
class EdgeExceptionHandlerTest {

    private final EdgeExceptionHandler handler = new EdgeExceptionHandler();

    @Test
    void aForbiddenActorIsForbidden() {
        var response = handler.forbidden(new ForbiddenException("not a member of shop 7"));
        assertEquals(HttpStatus.FORBIDDEN, response.getStatusCode());
        assertEquals("FORBIDDEN", response.getBody().error().code());
        assertEquals("not a member of shop 7", response.getBody().error().message());
    }

    /**
     * Fails if a stale screen is reported as a crash. Two merchants editing one
     * price must be told to reload, not to retry forever.
     */
    @Test
    void aStaleVersionIsAConflict() {
        var response = handler.stale(new OptimisticLockException("product 5 is not at version 2"));
        assertEquals(HttpStatus.CONFLICT, response.getStatusCode());
        assertEquals("STALE_STATE", response.getBody().error().code());
    }

    @Test
    void anOutOfOrderRequestIsAConflict() {
        var response = handler.illegalState(new IllegalStateException("only a DRAFT can be submitted"));
        assertEquals(HttpStatus.CONFLICT, response.getStatusCode());
        assertEquals("ILLEGAL_STATE", response.getBody().error().code());
    }

    @Test
    void aMalformedRequestIsABadRequest() {
        var response = handler.badRequest(new IllegalArgumentException("an AI product needs a plan"));
        assertEquals(HttpStatus.BAD_REQUEST, response.getStatusCode());
        assertEquals("BAD_REQUEST", response.getBody().error().code());
    }

    @Test
    void aMissingResourceIsNotFound() {
        var response = handler.missing(new NoSuchElementException("unknown product 9"));
        assertEquals(HttpStatus.NOT_FOUND, response.getStatusCode());
        assertEquals("NOT_FOUND", response.getBody().error().code());
    }

    @Test
    void anUnavailableWorkspaceAuthorityIsServiceUnavailable() {
        var response = handler.workspaceAuthorityUnavailable(
                new WorkspaceAuthorityUnavailableException("Billing is unreachable"));
        assertEquals(HttpStatus.SERVICE_UNAVAILABLE, response.getStatusCode());
        assertEquals("WORKSPACE_AUTHORITY_UNAVAILABLE", response.getBody().error().code());
    }
    @Test
    void malformedParametersAndBodiesAreBadRequests() {
        var mismatch = new org.springframework.web.method.annotation.MethodArgumentTypeMismatchException(
                "abc", Long.class, "shopId", null, new NumberFormatException("abc"));
        var typeResponse = handler.typeMismatch(mismatch);
        assertEquals(HttpStatus.BAD_REQUEST, typeResponse.getStatusCode());
        assertEquals("invalid shopId: abc", typeResponse.getBody().error().message());

        var missing = new org.springframework.web.bind.MissingServletRequestParameterException(
                "shopId", "long");
        var missingResponse = handler.missingParameter(missing);
        assertEquals(HttpStatus.BAD_REQUEST, missingResponse.getStatusCode());
        assertEquals("missing parameter: shopId", missingResponse.getBody().error().message());

        var unreadable = new org.springframework.http.converter.HttpMessageNotReadableException(
                "bad json", (org.springframework.http.HttpInputMessage) null);
        var bodyResponse = handler.unreadableBody(unreadable);
        assertEquals(HttpStatus.BAD_REQUEST, bodyResponse.getStatusCode());
        assertEquals("malformed request body", bodyResponse.getBody().error().message());
    }

    @Test
    void anOversizedMediaUploadIsPayloadTooLarge() {
        var response = handler.mediaTooLarge(
                new com.frostloom.market.edge.media.MediaTooLargeException("image must be at most 2 MiB"));
        assertEquals(HttpStatus.PAYLOAD_TOO_LARGE, response.getStatusCode());
        assertEquals("PAYLOAD_TOO_LARGE", response.getBody().error().code());
    }

}
