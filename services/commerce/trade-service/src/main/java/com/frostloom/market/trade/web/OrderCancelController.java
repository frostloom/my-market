package com.frostloom.market.trade.web;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.order.OrderReader;
import com.frostloom.market.trade.order.OrderView;
import com.frostloom.market.trade.payment.PaymentService;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The buyer's cancellation of an unpaid order.
 *
 * <p>The buyer is the verified principal; the order's owner is read from the
 * checkout, never from the request. The command closes the checkout, releases
 * the stock holds and the locked coupons together, and returns the order as
 * it now stands. A retried cancel of a closed order is the same fact stated
 * twice.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/orders")
public class OrderCancelController {

    private final PaymentService payments;
    private final OrderReader orders;

    public OrderCancelController(PaymentService payments, OrderReader orders) {
        this.payments = payments;
        this.orders = orders;
    }

    @PostMapping("/{orderId}/cancel")
    public ResponseEntity<OrderView> cancel(PrincipalContext principal, @PathVariable long orderId) {
        payments.cancelUnpaid(orderId, principal.subjectId());
        return ResponseEntity.ok(orders.find(orderId)
                .orElseThrow(() -> new NoSuchElementException("no order " + orderId)));
    }
}
