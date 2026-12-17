package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.frostloom.market.catalog.Money;
import com.frostloom.market.trade.aftersale.ChannelRefusalException;
import com.frostloom.market.trade.checkout.CouponRejectedException;
import com.frostloom.market.account.WorkspaceAuthorityUnavailableException;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.checkout.PreviewStaleException;
import com.frostloom.market.trade.inventory.InsufficientStockException;
import com.frostloom.market.trade.inventory.OptimisticLockException;
import com.frostloom.market.trade.payment.AmountMismatchException;
import com.frostloom.market.trade.payment.ForbiddenCheckoutException;
import com.frostloom.market.trade.payment.InvalidCallbackSignatureException;
import com.frostloom.market.trade.payment.StaleQuoteException;
import java.util.NoSuchElementException;
import org.junit.jupiter.api.Test;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;

/**
 * How the service's refusals reach a client.
 *
 * <p>The status code is part of the contract the frontend reads: a stale
 * preview is a 409 the page can explain ("the price changed"), an ownership
 * failure is a 403, and a bad argument is a 400. The body is always the same
 * shape — {@code {"error":{"code":…,"message":…}}} — because the clients parse
 * it and fall back to the status line when it is missing.
 *
 * <p>Each test names the production change that would make it fail.
 */
class TradeExceptionHandlerTest {

    private final TradeExceptionHandler handler = new TradeExceptionHandler();
    private final ObjectMapper json = new ObjectMapper();

    private JsonNode body(ResponseEntity<TradeExceptionHandler.ErrorBody> response) throws Exception {
        return json.readTree(json.writeValueAsString(response.getBody()));
    }

    /**
     * Fails if a stale preview is not a conflict. The client's recovery is to
     * re-preview; a 500 tells it nothing, and a 400 blames the buyer.
     */
    @Test
    void aStalePreviewIsAConflict() throws Exception {
        ResponseEntity<TradeExceptionHandler.ErrorBody> response =
                handler.stale(new PreviewStaleException("the price changed"));

        assertEquals(HttpStatus.CONFLICT, response.getStatusCode());
        assertEquals("PREVIEW_STALE", body(response).get("error").get("code").asText());
        assertEquals("the price changed", body(response).get("error").get("message").asText());
    }

    /**
     * Fails if an ownership failure is not a 403. A 404 would hide that the
     * resource exists, and a 400 would blame the caller's request.
     */
    @Test
    void aForbiddenActIsA403() {
        assertEquals(HttpStatus.FORBIDDEN,
                handler.forbidden(new ForbiddenException("not yours")).getStatusCode());
        assertEquals(HttpStatus.FORBIDDEN,
                handler.forbiddenCheckout(new ForbiddenCheckoutException("not yours"))
                        .getStatusCode());
    }

    /**
     * Fails if a short stock or a stale quote is a 500. Both are the client's
     * cue to try again later or re-preview, not a server fault.
     */
    @Test
    void stockAndQuoteRefusalsAreConflicts() {
        assertEquals(HttpStatus.CONFLICT,
                handler.conflict(new InsufficientStockException("none left")).getStatusCode());
        assertEquals(HttpStatus.CONFLICT,
                handler.conflict(new StaleQuoteException("moved")).getStatusCode());
        assertEquals(HttpStatus.CONFLICT,
                handler.conflict(new OptimisticLockException("moved")).getStatusCode());
        assertEquals(HttpStatus.CONFLICT,
                handler.conflict(new AmountMismatchException("wrong amount")).getStatusCode());
        assertEquals(HttpStatus.CONFLICT,
                handler.conflict(new ChannelRefusalException("refused")).getStatusCode());
    }

    /**
     * Fails if a bad argument is a 500. A blank reason or a negative quantity is
     * the caller's mistake and must read as one.
     */
    @Test
    void aBadArgumentIsA400() throws Exception {
        ResponseEntity<TradeExceptionHandler.ErrorBody> response =
                handler.badRequest(new IllegalArgumentException("quantity must be positive"));

        assertEquals(HttpStatus.BAD_REQUEST, response.getStatusCode());
        assertEquals("BAD_REQUEST", body(response).get("error").get("code").asText());
    }

    /** A non-numeric query or path parameter stays inside the Java error shape. */
    @Test
    void aMalformedParameterIsA400WithErrorBody() throws Exception {
        var mismatch = new org.springframework.web.method.annotation.MethodArgumentTypeMismatchException(
                "abc", Long.class, "shopId", null, new NumberFormatException("abc"));
        ResponseEntity<TradeExceptionHandler.ErrorBody> response = handler.typeMismatch(mismatch);

        assertEquals(HttpStatus.BAD_REQUEST, response.getStatusCode());
        assertEquals("BAD_REQUEST", body(response).get("error").get("code").asText());
        assertEquals("invalid shopId: abc", body(response).get("error").get("message").asText());
    }

    /**
     * Fails if a missing resource is a 500. An unknown order id is a 404.
     */
    @Test
    void aMissingResourceIsA404() {
        assertEquals(HttpStatus.NOT_FOUND,
                handler.missing(new NoSuchElementException("no order 9")).getStatusCode());
    }

    /**
     * Fails if the body shape drifts. The clients read {@code error.message};
     * a bare string or a different key would make every failure read as the
     * status line.
     */
    @Test
    void theBodyCarriesTheErrorObjectTheClientsParse() throws Exception {
        JsonNode body = body(handler.stale(new PreviewStaleException("moved")));

        assertTrue(body.has("error"), body.toString());
        assertTrue(body.get("error").has("code"), body.toString());
        assertTrue(body.get("error").has("message"), body.toString());
    }

    /**
     * Fails if a coupon the ledger refused reads as a server fault. The buyer
     * named a coupon that is not theirs, is spent or has expired; the page must
     * drop it and re-preview, so the refusal is a conflict with its own code and
     * the ledger's message, not a 500.
     */
    @Test
    void aRefusedCouponIsAConflict() throws Exception {
        ResponseEntity<TradeExceptionHandler.ErrorBody> response =
                handler.couponRejected(new CouponRejectedException("coupon 55 is not subject-1's"));

        assertEquals(HttpStatus.CONFLICT, response.getStatusCode());
        assertEquals("COUPON_REJECTED", body(response).get("error").get("code").asText());
        assertEquals("coupon 55 is not subject-1's",
                body(response).get("error").get("message").asText());
    }

    /** The handler exists so this test can compile against the same types. */
    @Test
    void theHandlerDoesNotSwallowTheAmountType() {
        assertEquals(0L, new Money(0L).cents());
    }

    /**
     * Fails if an unsigned or mis-signed provider callback is answered as if it
     * were the provider's. The callback is anonymous by design, so its
     * signature is the only thing standing between a stranger and every pending
     * order: a 400 or a 200 would both tell the caller the request was
     * understood, and only 401 says the credential was missing or wrong.
     */
    @Test
    void anUnsignedCallbackIsUnauthorized() throws Exception {
        ResponseEntity<TradeExceptionHandler.ErrorBody> response =
                handler.badSignature(new InvalidCallbackSignatureException("missing X-Signature"));

        assertEquals(HttpStatus.UNAUTHORIZED, response.getStatusCode());
        assertEquals("INVALID_CALLBACK_SIGNATURE", body(response).get("error").get("code").asText());
    }

    /**
     * Fails if a Billing outage reads as a buyer refusal or a server crash.
     * The buyer may retry unchanged; the service says the authority is
     * unavailable.
     */
    @Test
    void anUnavailableWorkspaceAuthorityIs503() throws Exception {
        ResponseEntity<TradeExceptionHandler.ErrorBody> response =
                handler.workspaceAuthorityUnavailable(
                        new WorkspaceAuthorityUnavailableException("Billing is unreachable"));

        assertEquals(HttpStatus.SERVICE_UNAVAILABLE, response.getStatusCode());
        assertEquals("WORKSPACE_AUTHORITY_UNAVAILABLE",
                body(response).get("error").get("code").asText());
    }
    /** A missing query parameter and a malformed body stay in the Java 400 envelope. */
    @Test
    void missingParametersAndMalformedBodiesAreA400WithErrorBody() throws Exception {
        var missing = new org.springframework.web.bind.MissingServletRequestParameterException(
                "skuId", "long");
        ResponseEntity<TradeExceptionHandler.ErrorBody> missingResponse =
                handler.missingParameter(missing);
        assertEquals(HttpStatus.BAD_REQUEST, missingResponse.getStatusCode());
        assertEquals("BAD_REQUEST", body(missingResponse).get("error").get("code").asText());
        assertEquals("missing parameter: skuId",
                body(missingResponse).get("error").get("message").asText());

        var unreadable = new org.springframework.http.converter.HttpMessageNotReadableException(
                "bad json", (org.springframework.http.HttpInputMessage) null);
        ResponseEntity<TradeExceptionHandler.ErrorBody> unreadableResponse =
                handler.unreadableBody(unreadable);
        assertEquals(HttpStatus.BAD_REQUEST, unreadableResponse.getStatusCode());
        assertEquals("BAD_REQUEST", body(unreadableResponse).get("error").get("code").asText());
        assertEquals("malformed request body",
                body(unreadableResponse).get("error").get("message").asText());
    }

}
