package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.payment.ForbiddenCheckoutException;
import com.frostloom.market.trade.payment.PaymentService;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.List;
import java.util.NoSuchElementException;
import org.junit.jupiter.api.Test;

/**
 * The local mock-payment completion endpoint.
 *
 * <p>It is wired only under the mock payment channel, and it still scopes the
 * attempt to the verified buyer. Settlement goes through the same
 * {@link PaymentService#handleCallback} path as a provider callback, so the
 * checkout's paid state, stock movement and fulfilment scheduling all follow.
 */
class MockPaymentControllerTest {

    private static final Clock CLOCK =
            Clock.fixed(Instant.parse("2026-12-06T10:00:00Z"), ZoneOffset.UTC);

    private final PaymentControllerCallbackTest.Store store =
            new PaymentControllerCallbackTest.Store();
    private final PaymentService service =
            new PaymentService(store, store, store, store, Runnable::run, CLOCK);
    private final MockPaymentController controller =
            new MockPaymentController(service, store);

    private static PrincipalContext principal(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    @Test
    void theBuyerCompletesTheirMockPaymentOnce() {
        MockPaymentController.CompleteView first =
                controller.complete(principal("subject-1"), 7L).getBody();
        MockPaymentController.CompleteView replay =
                controller.complete(principal("subject-1"), 7L).getBody();

        assertEquals(7L, first.tradeId());
        assertEquals("SUCCEEDED", first.status());
        assertEquals(first, replay);
        assertTrue(store.saved.contains("SUCCEEDED"));
        assertEquals(1L, store.saved.stream().filter("SUCCEEDED"::equals).count(),
                "a replayed completion must not settle twice");
    }

    @Test
    void anotherBuyerCannotCompleteSomeoneElsesPayment() {
        assertThrows(ForbiddenCheckoutException.class,
                () -> controller.complete(principal("subject-2"), 7L));
        assertTrue(store.saved.isEmpty(), "a refused completion writes nothing");
    }

    @Test
    void anUnknownTradeIsNotFound() {
        assertThrows(NoSuchElementException.class,
                () -> controller.complete(principal("subject-1"), 99L));
    }
}
