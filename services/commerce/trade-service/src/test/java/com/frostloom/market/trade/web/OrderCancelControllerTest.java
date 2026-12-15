package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.order.OrderLineView;
import com.frostloom.market.trade.order.OrderView;
import com.frostloom.market.trade.payment.PaymentService;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.List;
import org.junit.jupiter.api.Test;

class OrderCancelControllerTest {

    private static final Clock CLOCK =
            Clock.fixed(Instant.parse("2026-12-15T10:00:00Z"), ZoneOffset.UTC);

    private final OrderControllerTest.InMemoryPayments payments =
            new OrderControllerTest.InMemoryPayments("subject-1");
    private final PaymentService service =
            new PaymentService(payments, payments, payments, payments, payments, CLOCK);
    private final OrderControllerTest.InMemoryOrders orders = new OrderControllerTest.InMemoryOrders();
    private final OrderCancelController controller = new OrderCancelController(service, orders);

    @Test
    void theOwnerCancelsAnUnpaidOrder() {
        orders.put(new OrderView(42L, "subject-1", 2790L, 1L, "CLOSED", CLOCK.instant(),
                List.of(new OrderLineView(10L, 11L, 11L, 7L, 1L, 1990L, 2790L, "READY", "滤杯")),
                List.of(900L)));

        OrderView view = controller.cancel(buyer("subject-1"), 42L).getBody();

        assertEquals("CLOSED", view.status());
    }

    @Test
    void anotherBuyerCannotCancelAnOrder() {
        assertThrows(com.frostloom.market.trade.payment.ForbiddenCheckoutException.class,
                () -> controller.cancel(buyer("subject-2"), 42L));
    }

    private static PrincipalContext buyer(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }
}
