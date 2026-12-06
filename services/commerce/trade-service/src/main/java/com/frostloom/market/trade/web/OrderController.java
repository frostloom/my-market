package com.frostloom.market.trade.web;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.order.OrderReader;
import com.frostloom.market.trade.order.OrderView;
import java.util.List;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The buyer's orders.
 *
 * <p>An order id is not a secret: ids are sequential and guessable, so the
 * ownership check is what keeps one buyer out of another's order. A missing
 * order is a 404, not a 403 — it does not exist for anyone, and answering 403
 * would only suggest that it does.
 */
@RestController
// Gated on the same key as the wiring: without a datasource there is no
// service bean, and a controller that required one would fail the context.
// @ConditionalOnBean is not usable here — on a component-scanned controller
// it is evaluated before the configuration beans are registered, so it
// silently removes the endpoint even when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/orders")
public class OrderController {

    private final OrderReader orders;

    public OrderController(OrderReader orders) {
        this.orders = orders;
    }

    @GetMapping("/{orderId}")
    public ResponseEntity<OrderView> get(PrincipalContext principal, @PathVariable long orderId) {
        OrderView order = orders.find(orderId)
                .orElseThrow(() -> new NoSuchElementException("no order " + orderId));
        if (!order.subjectId().equals(principal.subjectId())) {
            throw new ForbiddenException("order " + orderId + " does not belong to "
                    + principal.subjectId());
        }
        return ResponseEntity.ok(order);
    }

    @GetMapping
    public ResponseEntity<List<OrderView>> list(PrincipalContext principal) {
        return ResponseEntity.ok(orders.listFor(principal.subjectId()));
    }
}
