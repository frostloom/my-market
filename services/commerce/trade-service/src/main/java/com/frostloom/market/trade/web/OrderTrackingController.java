package com.frostloom.market.trade.web;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.order.OrderReader;
import com.frostloom.market.trade.order.OrderTrackingReader;
import com.frostloom.market.trade.order.OrderTrackingView;
import com.frostloom.market.trade.order.OrderView;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The buyer's view of an order's logistics trajectory.
 *
 * <p>Ownership is checked against the order's stored subject before any
 * trajectory is read, matching the order detail endpoint: another buyer gets a
 * 403, and an unknown order is a 404.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/orders")
public class OrderTrackingController {

    private final OrderReader orders;
    private final OrderTrackingReader tracking;

    public OrderTrackingController(OrderReader orders, OrderTrackingReader tracking) {
        this.orders = orders;
        this.tracking = tracking;
    }

    @GetMapping("/{orderId}/tracking")
    public ResponseEntity<OrderTrackingView> tracking(PrincipalContext principal,
            @PathVariable long orderId) {
        OrderView order = orders.find(orderId)
                .orElseThrow(() -> new NoSuchElementException("no order " + orderId));
        if (!order.subjectId().equals(principal.subjectId())) {
            throw new ForbiddenException("order " + orderId + " does not belong to "
                    + principal.subjectId());
        }
        return ResponseEntity.ok(tracking.read(orderId)
                .orElseThrow(() -> new NoSuchElementException("no order " + orderId)));
    }
}
