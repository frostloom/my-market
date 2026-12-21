package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.order.OrderLineView;
import com.frostloom.market.trade.order.OrderReader;
import com.frostloom.market.trade.order.OrderTrackingReader;
import com.frostloom.market.trade.order.OrderTrackingView;
import com.frostloom.market.trade.order.OrderView;
import java.time.Instant;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/** The tracking read is scoped to the order's owner like the order itself. */
class OrderTrackingControllerTest {

    private static final Instant NOW = Instant.parse("2026-12-21T10:00:00Z");

    private static PrincipalContext buyer(String subject) {
        return new PrincipalContext(subject, "issuer", List.of("customer"),
                Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private final OrderReader orders = new OrderReader() {
        @Override
        public Optional<OrderView> find(long checkoutId) {
            return checkoutId == 42L
                    ? Optional.of(new OrderView(42L, "buyer-1", 1990L, 1L, "PAID", NOW,
                            List.of(new OrderLineView(10L, 11L, 12L, 7L, 1L, 1990L, 1990L, "SHIPPED",
                                    "滤杯", "SF123")), List.of(900L)))
                    : Optional.empty();
        }

        @Override
        public List<OrderView> listFor(String subjectId) {
            return List.of();
        }
    };

    private final OrderTrackingView view = new OrderTrackingView(42L, "PAID", NOW,
            List.of(new OrderTrackingView.LineTracking(10L, 12L, 7L, "滤杯", 1L, "SHIPPED",
                    "SF123", List.of(new OrderTrackingView.Event("SHIPMENT_DISPATCHED", NOW,
                            "SF123")))));

    private final OrderTrackingReader tracking = id -> id == 42L ? Optional.of(view)
            : Optional.empty();

    private final OrderTrackingController controller = new OrderTrackingController(orders, tracking);

    @Test
    void theOwnerReadsTheTrajectory() {
        OrderTrackingView result = controller.tracking(buyer("buyer-1"), 42L).getBody();
        assertEquals("SF123", result.lines().get(0).trackingRef());
        assertEquals("SHIPMENT_DISPATCHED", result.lines().get(0).events().get(0).stage());
    }

    @Test
    void anotherBuyerIsForbidden() {
        assertThrows(ForbiddenException.class, () -> controller.tracking(buyer("buyer-2"), 42L));
    }

    @Test
    void aMissingOrderIsNotFound() {
        assertThrows(NoSuchElementException.class, () -> controller.tracking(buyer("buyer-1"), 99L));
    }
}
