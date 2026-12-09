package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.order.ShopOrderReader;
import com.frostloom.market.trade.order.ShopOrderReader.ShopLine;
import com.frostloom.market.trade.order.ShopOrderReader.ShopOrder;
import java.time.Instant;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The merchant's order read.
 *
 * <p>What is pinned: the shop is the guard, not the caller's word. A merchant
 * reads only the shop they belong to, an order that holds none of that shop's
 * lines does not exist for them, and a caller who is not a member is refused
 * rather than handed an empty list — those are three different answers.
 */
class ShopOrderControllerTest {

    /** Only subject "owner" belongs to shop 7, as an OWNER. */
    private static final ShopMembershipService MEMBERSHIPS = new ShopMembershipService(
            (subjectId, shopId) -> "owner".equals(subjectId) && shopId == 7L
                    ? Optional.of(new ShopMembership(subjectId, shopId, "OWNER"))
                    : Optional.empty());

    private final InMemoryShopOrders orders = new InMemoryShopOrders();
    private final ShopOrderController controller =
            new ShopOrderController(orders, MEMBERSHIPS);

    private static PrincipalContext merchant(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("merchant-user"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private static ShopOrder order(long orderId, long shopId) {
        return new ShopOrder(orderId, shopId, "PAID", "2026-12-08T10:00:00Z",
                List.of(new ShopLine(91, 1, "手冲滤杯", 2, 12900, 25800, "SHIPPED", 3L)));
    }

    /**
     * Fails if the list is not gated on membership. A non-member reading a
     * shop's orders is the one thing this route must refuse.
     */
    @Test
    void aNonMemberIsRefused() {
        assertThrows(ForbiddenException.class, () -> controller.list(merchant("stranger"), 7L));
    }

    /**
     * Fails if the member's own shop is refused. The membership row is the
     * grant, and an owner holds VIEW_ORDERS.
     */
    @Test
    void aMemberReadsTheShopsOrders() {
        orders.put(order(4411, 7L));

        List<ShopOrder> mine = controller.list(merchant("owner"), 7L).getBody();

        assertEquals(1, mine.size());
        assertEquals(4411L, mine.get(0).orderId());
        assertEquals("手冲滤杯", mine.get(0).lines().get(0).productName());
    }

    /**
     * Fails if an order that holds none of the shop's lines is served. To this
     * shop it does not exist, and a 403 would only confirm the id.
     */
    @Test
    void anOrderWithNoneOfTheShopsLinesDoesNotExist() {
        orders.put(order(4412, 9L));

        assertThrows(NoSuchElementException.class,
                () -> controller.get(merchant("owner"), 7L, 4412L));
    }

    /** Fails if the single read bypasses the same membership guard as the list. */
    @Test
    void theSingleReadIsGatedToo() {
        orders.put(order(4411, 7L));

        assertThrows(ForbiddenException.class,
                () -> controller.get(merchant("stranger"), 7L, 4411L));
        assertTrue(controller.get(merchant("owner"), 7L, 4411L).getBody().lines().size() == 1);
    }

    /** A reader holding one shop's orders. */
    static final class InMemoryShopOrders implements ShopOrderReader {
        private final Map<Long, ShopOrder> byId = new HashMap<>();

        void put(ShopOrder order) {
            byId.put(order.orderId(), order);
        }

        @Override
        public List<ShopOrder> forShop(long shopId) {
            return byId.values().stream().filter(o -> o.shopId() == shopId).toList();
        }

        @Override
        public Optional<ShopOrder> findForShop(long shopId, long orderId) {
            return Optional.ofNullable(byId.get(orderId)).filter(o -> o.shopId() == shopId);
        }
    }
}
