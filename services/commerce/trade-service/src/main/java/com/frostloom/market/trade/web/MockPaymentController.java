package com.frostloom.market.trade.web;

import com.frostloom.market.catalog.Money;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.payment.ForbiddenCheckoutException;
import com.frostloom.market.trade.payment.PaymentAttempt;
import com.frostloom.market.trade.payment.PaymentRepository;
import com.frostloom.market.trade.payment.PaymentService;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * Local completion for the mock payment channel.
 *
 * <p>This endpoint exists only when the deployment explicitly selects
 * {@code commerce.payment.channel=mock}. It lets the buyer's local checkout
 * finish the provider step that a real channel would perform through its own
 * cashier, without exposing an unsigned callback in any other channel. The
 * caller is the verified buyer of the attempt; settlement still runs through
 * {@link PaymentService#handleCallback} so the order transitions and
 * fulfilment scheduling stay on the same path as a real provider callback.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@ConditionalOnProperty(prefix = "commerce.payment", name = "channel", havingValue = "mock")
@RequestMapping("/api/payments/mock")
public class MockPaymentController {

    private final PaymentService payments;
    private final PaymentRepository repository;

    public MockPaymentController(PaymentService payments, PaymentRepository repository) {
        this.payments = payments;
        this.repository = repository;
    }

    /** Marks the buyer's mock payment successful, idempotently. */
    @PostMapping("/{tradeId}/complete")
    public ResponseEntity<CompleteView> complete(PrincipalContext principal,
            @PathVariable long tradeId) {
        PaymentAttempt attempt = repository.findAttempt(tradeId)
                .orElseThrow(() -> new NoSuchElementException("no payment attempt " + tradeId));
        if (!attempt.subjectId().equals(principal.subjectId())) {
            throw new ForbiddenCheckoutException(
                    "payment " + tradeId + " does not belong to " + principal.subjectId());
        }
        payments.handleCallback("mock", tradeId, new Money(attempt.amountCents()), "SUCCESS");
        return ResponseEntity.ok(new CompleteView(tradeId, "SUCCEEDED"));
    }

    /** The settled mock payment. */
    public record CompleteView(long tradeId, String status) {
    }
}
