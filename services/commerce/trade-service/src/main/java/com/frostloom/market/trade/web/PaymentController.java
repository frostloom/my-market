package com.frostloom.market.trade.web;

import com.frostloom.market.catalog.Money;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.payment.CallbackPayloads;
import com.frostloom.market.trade.payment.CallbackSignatures;
import com.frostloom.market.trade.payment.InvalidCallbackSignatureException;
import com.frostloom.market.trade.payment.PaymentChannel;
import com.frostloom.market.trade.payment.PaymentService;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestHeader;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * Opening a payment and receiving the provider's callback.
 *
 * <p>Opening is the buyer's own action: the service refuses a checkout that is
 * not theirs, and the amount in the body is checked against the quote the
 * checkout carries — the client's number is a confirmation, never a price.
 *
 * <p>The callback is the provider's, not the buyer's. It carries no principal,
 * so its HMAC signature is the entire trust boundary — the same rule the Go
 * BFF applies to this same endpoint. The body is read as raw bytes because that
 * is what the provider signed; parsing first would verify the wrong bytes.
 */
@RestController
// Gated on the same key as the wiring: without a datasource there is no
// service bean, and a controller that required one would fail the context.
// @ConditionalOnBean is not usable here — on a component-scanned controller
// it is evaluated before the configuration beans are registered, so it
// silently removes the endpoint even when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/payments")
public class PaymentController {

    private final PaymentService payments;
    private final CallbackSignatures signatures;
    private final CallbackPayloads payloads;

    public PaymentController(PaymentService payments, CallbackSignatures signatures,
            CallbackPayloads payloads) {
        this.payments = payments;
        this.signatures = signatures;
        this.payloads = payloads;
    }

    /**
     * Opens (or replays) the payment attempt.
     *
     * <p>{@code operationId} is the buyer's pay command; a double-clicked button
     * returns the attempt it already opened.
     */
    @PostMapping("/checkouts/{checkoutId}/begin")
    public ResponseEntity<BeginView> begin(PrincipalContext principal, @PathVariable long checkoutId,
            @RequestBody BeginRequest request) {
        PaymentService.StartedPayment started = payments.beginPaymentWithChannel(checkoutId,
                principal.subjectId(), new Money(request.amountCents()), request.quoteVersion(),
                request.operationId());
        PaymentChannel.Instruction instruction = started.instruction();
        return ResponseEntity.ok(new BeginView(started.tradeId(), checkoutId,
                started.amountCents(), instruction.provider(), instruction.providerTradeNo(),
                instruction.payUrl()));
    }

    /**
     * The provider's callback.
     *
     * <p>Unauthenticated by user token by design: the provider is not a platform
     * user. It is authenticated by signature, and the service then refuses an
     * amount that does not match the stored attempt, so a callback that is
     * merely replayed cannot settle an order at a different price.
     */
    @PostMapping("/callback")
    public ResponseEntity<Void> callback(@RequestBody byte[] body,
            @RequestHeader(value = CallbackSignatures.HEADER, required = false) String signature) {
        if (!signatures.verify(body, signature)) {
            throw new InvalidCallbackSignatureException(
                    "the provider callback did not carry a valid " + CallbackSignatures.HEADER);
        }
        CallbackPayloads.CallbackPayload request = payloads.parse(body);
        payments.handleCallback(request.provider(), request.tradeId(),
                new Money(request.amountCents()), request.status());
        return ResponseEntity.ok().build();
    }

    /** An open-payment command; {@code subjectId} is accepted and ignored. */
    public record BeginRequest(long amountCents, long quoteVersion, String operationId,
            String subjectId) {
    }

    /** What the attempt opened, plus any provider instruction from the configured channel. */
    public record BeginView(long tradeId, long checkoutId, long amountCents, String provider,
            String providerTradeNo, String payUrl) {
    }
}
