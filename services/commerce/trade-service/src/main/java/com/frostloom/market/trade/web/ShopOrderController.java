package com.frostloom.market.trade.web;

import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.merchant.ShopPermission;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.order.ShopOrderReader;
import com.frostloom.market.trade.order.ShopOrderReader.ShopOrder;
import java.util.List;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The merchant's orders.
 *
 * <p>The buyer's order reader answers "my orders"; this answers "my shop's
 * orders", and the guard is membership of the shop in the path, read from the
 * verified principal on every request. A merchant who is not a member is
 * refused rather than shown an empty list — the two mean different things.
 *
 * <p>An order that holds none of the shop's lines is a 404, not a 403: to this
 * shop it does not exist, and a 403 would only confirm the id.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/shops/{shopId}/orders")
public class ShopOrderController {

    private final ShopOrderReader orders;
    private final ShopMembershipService memberships;

    public ShopOrderController(ShopOrderReader orders, ShopMembershipService memberships) {
        this.orders = orders;
        this.memberships = memberships;
    }

    @GetMapping
    public ResponseEntity<List<ShopOrder>> list(PrincipalContext principal,
            @PathVariable long shopId) {
        requireMember(principal, shopId);
        return ResponseEntity.ok(orders.forShop(shopId));
    }

    @GetMapping("/{orderId}")
    public ResponseEntity<ShopOrder> get(PrincipalContext principal, @PathVariable long shopId,
            @PathVariable long orderId) {
        requireMember(principal, shopId);
        return ResponseEntity.ok(orders.findForShop(shopId, orderId)
                .orElseThrow(() -> new NoSuchElementException(
                        "order " + orderId + " has no line of shop " + shopId)));
    }

    /**
     * Refuses a caller who does not run the shop.
     *
     * <p>{@link ShopPermission#VIEW_ORDERS} is the staff-level right, kept
     * separate from deciding an after-sale: reading the queue is routine work,
     * while refunding is the owner's.
     */
    private void requireMember(PrincipalContext principal, long shopId) {
        if (!memberships.authorize(principal.subjectId(), shopId, ShopPermission.VIEW_ORDERS)
                .allowed()) {
            throw new ForbiddenException(
                    principal.subjectId() + " may not read shop " + shopId + "'s orders");
        }
    }
}
