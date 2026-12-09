package com.frostloom.market.trade.web;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.review.JdbcDeliveryStore;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * Confirming receipt of a delivered line.
 *
 * <p>The buyer confirms, because only the buyer can say the parcel arrived. The
 * carrier's shipment record says the parcel left; this says it was received,
 * and it is the fact a review's entitlement is keyed by.
 *
 * <p>{@code operationId} is the confirm command: a redelivered request carries
 * the same one and returns the delivery it already recorded. A line with no
 * shipped parcel is a 409, not a 404 — the line exists and the request is
 * understood; it is the state that refuses.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api")
public class DeliveryController {

    private final JdbcDeliveryStore deliveries;

    public DeliveryController(JdbcDeliveryStore deliveries) {
        this.deliveries = deliveries;
    }

    /**
     * Confirms the line's parcel was received.
     *
     * <p>An already-delivered line answers with the recorded delivery rather
     * than an error: a retried confirmation is the same fact stated twice.
     */
    @PostMapping("/orders/{orderId}/lines/{lineId}/delivery")
    public ResponseEntity<DeliveryView> confirm(PrincipalContext principal,
            @PathVariable long orderId, @PathVariable long lineId,
            @RequestBody ConfirmRequest request) {
        String operationId = request.operationId();
        if (operationId == null || operationId.isBlank()) {
            throw new IllegalArgumentException("a delivery confirmation needs the client's operation id");
        }
        return deliveries.confirm(principal.subjectId(), orderId, lineId, operationId)
                .map(delivery -> ResponseEntity.ok(new DeliveryView(delivery.deliveryId(),
                        delivery.orderId(), delivery.lineId(), "DELIVERED")))
                .orElseThrow(() -> new IllegalStateException("order " + orderId + " line " + lineId
                        + " has no shipped parcel to confirm"));
    }

    /** A confirm command. {@code subjectId} is accepted and ignored. */
    public record ConfirmRequest(String operationId, String subjectId) {
    }

    /** The recorded delivery. */
    public record DeliveryView(long deliveryId, long orderId, long lineId, String status) {
    }
}
