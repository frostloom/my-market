package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.aftersale.AfterSaleHistory;
import com.frostloom.market.trade.checkout.ForbiddenException;
import java.time.Instant;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The buyer and merchant after-sale history reads.
 *
 * <p>What is pinned: a buyer sees only their own requests, a merchant must be
 * a member of the shop in the path, and a request outside the caller's scope
 * reads as missing. Lists return finished and open requests together with the
 * limit passed through.
 */
class AfterSaleHistoryControllerTest {

    /** Only subject "owner" belongs to shop 7, as an OWNER. */
    private static final ShopMembershipService MEMBERSHIPS = new ShopMembershipService(
            (subjectId, shopId) -> "owner".equals(subjectId) && shopId == 7L
                    ? Optional.of(new ShopMembership(subjectId, shopId, "OWNER"))
                    : Optional.empty());

    private final InMemoryHistory history = new InMemoryHistory();
    private final AfterSaleHistoryController controller =
            new AfterSaleHistoryController(history, MEMBERSHIPS);

    private static PrincipalContext caller(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("buyer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private static AfterSaleHistory.Entry entry(long requestId, long shopId, String subject,
            String status) {
        return new AfterSaleHistory.Entry(requestId, 91, shopId, subject, "手冲滤杯", 2, 25800,
                "漏发了", status, 3, 7, "2026-12-08T10:00:00Z");
    }

    /**
     * Fails if a non-member can read a shop's after-sale history. The refused
     * caller must not reach the history query.
     */
    @Test
    void aNonMemberCannotReadShopHistoryOrDetail() {
        history.put(entry(41, 7, "buyer-1", "REQUESTED"));

        assertThrows(ForbiddenException.class,
                () -> controller.shopList(caller("stranger"), 7L, 100));
        assertThrows(ForbiddenException.class,
                () -> controller.shopRequest(caller("stranger"), 7L, 41));
        assertTrue(history.reads.isEmpty(), "a refused caller still read history");
    }

    /**
     * Fails if the buyer's list or detail ignores the verified subject. Another
     * buyer's request is missing rather than returned.
     */
    @Test
    void aBuyerReadsOnlyTheirOwnRequests() {
        history.put(entry(41, 7, "buyer-1", "SUCCEEDED"));
        history.put(entry(42, 7, "buyer-2", "REQUESTED"));

        var list = controller.mine(caller("buyer-1"), 25, null).getBody();
        assertEquals(1, list.size());
        assertEquals(41L, list.get(0).requestId());
        assertEquals("SUCCEEDED", list.get(0).status());
        assertEquals("手冲滤杯", list.get(0).productName());
        assertEquals(List.of("subject:buyer-1:25"), history.reads);

        var detail = controller.myRequest(caller("buyer-1"), 41).getBody();
        assertEquals(25800L, detail.refundCents());
        assertEquals("漏发了", detail.reason());
        assertEquals(7L, detail.generation());

        assertThrows(NoSuchElementException.class,
                () -> controller.myRequest(caller("buyer-1"), 42));
        assertThrows(NoSuchElementException.class,
                () -> controller.myRequest(caller("buyer-1"), 99));
    }

    /**
     * Fails if the buyer's order-scoped list ignores the order id or accepts a
     * non-positive one.
     */
    @Test
    void anOrderScopedListPassesTheOrderToHistory() {
        history.put(entry(41, 7, "buyer-1", "REQUESTED"));

        var list = controller.mine(caller("buyer-1"), 25, 42L).getBody();
        assertTrue(list.isEmpty());

        assertThrows(IllegalArgumentException.class,
                () -> controller.mine(caller("buyer-1"), 25, 0L));
        assertEquals(List.of("subject-order:buyer-1:42:25"), history.reads);
    }

    /**
     * Fails if a member's shop list or detail loses the shop scope or the
     * request snapshot.
     */
    @Test
    void aMemberReadsTheirShopsHistoryAndForeignRequestsAreMissing() {
        history.put(entry(41, 7, "buyer-1", "REQUESTED"));
        history.put(entry(42, 7, "buyer-1", "REJECTED"));
        history.put(entry(43, 9, "buyer-1", "REQUESTED"));

        var list = controller.shopList(caller("owner"), 7L, 20).getBody();
        assertEquals(2, list.size());
        assertEquals(41L, list.get(0).requestId());
        assertEquals(42L, list.get(1).requestId());
        assertEquals("REJECTED", list.get(1).status());
        assertEquals(List.of("shop:7:20"), history.reads);

        var detail = controller.shopRequest(caller("owner"), 7L, 41).getBody();
        assertEquals(7L, detail.shopId());
        assertEquals(3L, detail.version());
        assertEquals("2026-12-08T10:00:00Z", detail.createdAt());

        assertThrows(NoSuchElementException.class,
                () -> controller.shopRequest(caller("owner"), 7L, 43));
    }

    /** A history reader over a small in-memory table. */
    static final class InMemoryHistory implements AfterSaleHistory {
        private final Map<Long, Entry> byId = new LinkedHashMap<>();
        final List<String> reads = new ArrayList<>();

        void put(Entry entry) {
            byId.put(entry.requestId(), entry);
        }

        @Override
        public List<Entry> forSubject(String subjectId, int limit) {
            reads.add("subject:" + subjectId + ":" + limit);
            return byId.values().stream()
                    .filter(e -> e.subjectId().equals(subjectId))
                    .limit(limit)
                    .toList();
        }

        @Override
        public List<Entry> forSubjectOrder(String subjectId, long orderId, int limit) {
            reads.add("subject-order:" + subjectId + ":" + orderId + ":" + limit);
            return List.of();
        }

        @Override
        public Optional<Entry> findForSubject(long requestId, String subjectId) {
            return Optional.ofNullable(byId.get(requestId))
                    .filter(e -> e.subjectId().equals(subjectId));
        }

        @Override
        public List<Entry> forShop(long shopId, int limit) {
            reads.add("shop:" + shopId + ":" + limit);
            return byId.values().stream()
                    .filter(e -> e.shopId() == shopId)
                    .limit(limit)
                    .toList();
        }

        @Override
        public Optional<Entry> findForShop(long requestId, long shopId) {
            return Optional.ofNullable(byId.get(requestId))
                    .filter(e -> e.shopId() == shopId);
        }
    }
}
