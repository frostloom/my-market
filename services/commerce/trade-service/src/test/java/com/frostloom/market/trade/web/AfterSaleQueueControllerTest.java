package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.aftersale.AfterSaleQueue;
import com.frostloom.market.trade.checkout.ForbiddenException;
import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import org.junit.jupiter.api.Test;

/**
 * The platform's after-sale queue.
 *
 * <p>What is pinned: the queue is the platform's, so a merchant is refused
 * rather than shown every shop's disputes; the state filter is passed through
 * as the server's vocabulary; and the rows carry the request's own snapshot —
 * the amount and reason the buyer filed — not a recomputation.
 */
class AfterSaleQueueControllerTest {

    private final RecordingQueue queue = new RecordingQueue();
    private final AfterSaleQueueController controller = new AfterSaleQueueController(queue);

    private static PrincipalContext operator() {
        return new PrincipalContext("ops-1", "https://issuer.example/realms/my-market",
                List.of("platform-operator"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private static PrincipalContext merchant() {
        return new PrincipalContext("merchant-1", "https://issuer.example/realms/my-market",
                List.of("merchant-user"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    /**
     * Fails if the queue is readable by any authenticated caller. Every shop's
     * disputes in one list is exactly what a merchant must not see.
     */
    @Test
    void aMerchantCannotReadThePlatformQueue() {
        assertThrows(ForbiddenException.class, () -> controller.queue(merchant(), null, 100));
        assertTrue(queue.reads.isEmpty(), "a refused caller still read the queue");
    }

    @Test
    void anOperatorReadsTheOpenRequests() {
        var response = controller.queue(operator(), "REFUNDING", 25);

        assertEquals(List.of("REFUNDING", "25"), queue.reads.get(0));
        assertEquals(1, response.getBody().size());
        var row = response.getBody().get(0);
        assertEquals(41L, row.requestId());
        assertEquals(25800L, row.refundCents());
        assertEquals("漏发了", row.reason());
        assertEquals(7L, row.generation());
    }

    /** A queue that records the filter and hands back one row. */
    static final class RecordingQueue implements AfterSaleQueue {
        final List<List<String>> reads = new ArrayList<>();

        @Override
        public List<Entry> open(String state, int limit) {
            reads.add(List.of(state == null ? "" : state, String.valueOf(limit)));
            return List.of(new Entry(41, 91, 7, "buyer-1", "手冲滤杯", 2, 25800, "漏发了",
                    "REFUNDING", 3, 7, "2026-12-08T10:00:00Z"));
        }
    }
}
