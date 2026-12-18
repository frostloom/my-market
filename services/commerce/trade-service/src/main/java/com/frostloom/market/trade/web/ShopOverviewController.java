package com.frostloom.market.trade.web;

import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.merchant.ShopPermission;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.order.ShopOverviewReader;
import com.frostloom.market.trade.order.ShopOverviewReader.Overview;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/** Merchant dashboard summary, scoped by shop membership. */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/shops/{shopId}/overview")
public class ShopOverviewController {

    private final ShopOverviewReader overview;
    private final ShopMembershipService memberships;

    public ShopOverviewController(ShopOverviewReader overview, ShopMembershipService memberships) {
        this.overview = overview;
        this.memberships = memberships;
    }

    @GetMapping
    public ResponseEntity<Overview> get(PrincipalContext principal, @PathVariable long shopId) {
        if (!memberships.authorize(principal.subjectId(), shopId, ShopPermission.VIEW_ORDERS)
                .allowed()) {
            throw new ForbiddenException(
                    principal.subjectId() + " may not read shop " + shopId + "'s overview");
        }
        return ResponseEntity.ok(overview.forShop(shopId));
    }
}
