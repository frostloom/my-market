package com.frostloom.market.trade.web;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.aftersale.AfterSaleDecision;
import com.frostloom.market.trade.aftersale.AfterSaleService;
import com.frostloom.market.trade.checkout.ForbiddenException;
import org.springframework.http.HttpStatus;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * After-sale requests, merchant decisions and refund execution.
 *
 * <p>The request is the buyer's: the subject comes from the token, and the
 * service refuses a line that is not theirs. The decision is the merchant's:
 * the actor is derived from the verified subject's shop membership, never from
 * a body field, and the service refuses an actor who does not operate the line's
 * shop.
 */
@RestController
// Gated on the same key as the wiring: without a datasource there is no
// service bean, and a controller that required one would fail the context.
// @ConditionalOnBean is not usable here — on a component-scanned controller
// it is evaluated before the configuration beans are registered, so it
// silently removes the endpoint even when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api")
public class AfterSaleController {

    private final AfterSaleService afterSales;

    public AfterSaleController(AfterSaleService afterSales) {
        this.afterSales = afterSales;
    }

    /**
     * Requests an after-sale against one of the buyer's paid lines.
     *
     * <p>{@code operationId} is the buyer's command key: a retried request
     * returns the original rather than claiming the units twice.
     */
    @PostMapping("/orders/lines/{lineId}/after-sales")
    public ResponseEntity<RequestView> request(PrincipalContext principal, @PathVariable long lineId,
            @RequestBody RequestAfterSaleRequest request) {
        long requestId = afterSales.requestAfterSale(principal.subjectId(), lineId,
                request.quantity(), request.reason(), request.operationId(), request.evidenceRefs());
        return ResponseEntity.status(HttpStatus.CREATED)
                .body(new RequestView(requestId, lineId, afterSales.requestStatus(requestId)));
    }

    /**
     * The merchant's decision.
     *
     * <p>The actor is the verified subject, never a field in the body. The
     * service reads that subject's membership of the <em>line's</em> shop, so a
     * caller who names a shop id they do not belong to is refused.
     */
    @PostMapping("/after-sales/{requestId}/decision")
    public ResponseEntity<RequestView> decide(PrincipalContext principal,
            @PathVariable long requestId, @RequestBody DecisionRequest request) {
        AfterSaleDecision decision = parseDecision(request.decision());
        afterSales.merchantDecision(principal.subjectId(), requestId, decision,
                request.expectedVersion());
        return ResponseEntity.ok(new RequestView(requestId, 0L,
                decision == AfterSaleDecision.APPROVE ? "REFUNDING" : "REJECTED"));
    }

    /**
     * Executes an approved refund.
     *
     * <p>This is a platform-operator action, not the buyer's and not the
     * merchant's: it moves money out of the platform, and the request it acts
     * on was already approved by the shop. The role is read from the verified
     * principal, and the generation is the lease the worker read.
     */
    @PostMapping("/after-sales/{requestId}/refund")
    public ResponseEntity<RequestView> refund(PrincipalContext principal, @PathVariable long requestId,
            @RequestBody RefundRequest request) {
        if (!principal.roleSet().contains("platform-operator")
                && !principal.roleSet().contains("admin")) {
            throw new ForbiddenException(principal.subjectId()
                    + " is not a platform operator; only an operator may execute a refund");
        }
        afterSales.executeRefund(requestId, request.generation());
        return ResponseEntity.ok(new RequestView(requestId, 0L, "SUCCEEDED"));
    }

    private static AfterSaleDecision parseDecision(String raw) {
        if (raw == null || raw.isBlank()) {
            throw new IllegalArgumentException("decision is required");
        }
        try {
            return AfterSaleDecision.valueOf(raw.trim());
        } catch (IllegalArgumentException unknown) {
            throw new IllegalArgumentException("unknown decision: " + raw);
        }
    }

    /** An after-sale command; {@code subjectId} is accepted and ignored. */
    public record RequestAfterSaleRequest(int quantity, String reason, String operationId,
            String subjectId, java.util.List<String> evidenceRefs) {
        public RequestAfterSaleRequest(int quantity, String reason, String operationId,
                String subjectId) {
            this(quantity, reason, operationId, subjectId, java.util.List.of());
        }
    }

    /** A merchant's decision. */
    public record DecisionRequest(String decision, long expectedVersion, long shopId,
            String actor) {
    }

    /** An execution lease. */
    public record RefundRequest(long generation) {
    }

    /** What happened to the request. */
    public record RequestView(long requestId, long lineId, String status) {
    }
}
