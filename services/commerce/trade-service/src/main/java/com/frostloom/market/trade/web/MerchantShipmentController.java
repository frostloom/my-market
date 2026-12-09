package com.frostloom.market.trade.web;

import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.merchant.ShopPermission;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.fulfillment.MerchantShipping;
import com.frostloom.market.trade.fulfillment.MerchantShipping.Shipped;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The merchant's hand-over.
 *
 * <p>When no carrier is configured the worker's physical path refuses, so a
 * parcel line waits forever. The merchant physically hands the parcel to a
 * courier; this is where they say so. The waybill is the reference to trace it
 * by, and the version is the one the merchant's screen read — a stale one loses
 * so two people on one row cannot both mark it shipped.
 *
 * <p>The shop is the guard, read from the verified principal: a merchant may
 * only mark a line of a shop they belong to. The body carries no shop and no
 * actor; both would be claims, and the token is the fact.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/shops/{shopId}/orders/{orderId}/lines/{lineId}")
public class MerchantShipmentController {

    private final MerchantShipping shipments;
    private final ShopMembershipService memberships;

    public MerchantShipmentController(MerchantShipping shipments,
            ShopMembershipService memberships) {
        this.shipments = shipments;
        this.memberships = memberships;
    }

    /** A hand-over command. {@code subjectId} is accepted and ignored. */
    public record ShipRequest(String trackingRef, long expectedVersion, String subjectId) {
    }

    @PostMapping("/ship")
    public ResponseEntity<Shipped> ship(PrincipalContext principal, @PathVariable long shopId,
            @PathVariable long orderId, @PathVariable long lineId,
            @RequestBody ShipRequest request) {
        if (!memberships.authorize(principal.subjectId(), shopId, ShopPermission.MANAGE_ORDERS)
                .allowed()) {
            throw new ForbiddenException(principal.subjectId()
                    + " may not ship for shop " + shopId);
        }
        return ResponseEntity.ok(shipments.ship(principal.subjectId(), shopId, orderId, lineId,
                request.trackingRef(), request.expectedVersion()));
    }
}
