package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.merchant.ShopPermission;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.inventory.ShopInventoryReader;
import com.frostloom.market.trade.inventory.ShopStockWriter;
import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;

class ShopInventoryControllerTest {

    private final InMemoryInventory inventory = new InMemoryInventory();
    private final InMemoryWriter writer = new InMemoryWriter();
    private final ShopMembershipService memberships =
            new ShopMembershipService(new InMemoryMembershipRepository());
    private final ShopInventoryController controller =
            new ShopInventoryController(inventory, writer, memberships);

    private static PrincipalContext principal(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("merchant-user"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    @Test
    void nonMembersCannotReadOrChangeShopStock() {
        assertThrows(ForbiddenException.class,
                () -> controller.list(principal("outsider"), 7L));
        assertThrows(ForbiddenException.class, () -> controller.stockIn(principal("outsider"), 7L,
                5001L, new ShopInventoryController.StockInRequest(5, "补货", "k1")));
        assertEquals(0, writer.calls);
    }

    @Test
    void memberListsStockAndRecordsStockIn() {
        inventory.stock.add(new ShopInventoryReader.StockRow(5001L, 5001L, 7L, "保温杯",
                "PUBLISHED", 10, 0, 0, 0, 0, 10, 1));
        var listed = controller.list(principal("owner-1"), 7L).getBody();
        assertEquals(1, listed.size());
        assertEquals(10, listed.getFirst().ordinaryAvailable());

        var updated = controller.stockIn(principal("owner-1"), 7L, 5001L,
                new ShopInventoryController.StockInRequest(5, "补货", "stock-1")).getBody();
        assertEquals(10, updated.ordinaryAvailable(), "the fake reader returns its seeded row");
        assertEquals(1, writer.calls);

        assertThrows(IllegalArgumentException.class, () -> controller.stockIn(principal("owner-1"),
                7L, 5001L, new ShopInventoryController.StockInRequest(0, "", "k2")));
        assertThrows(IllegalArgumentException.class, () -> controller.stockIn(principal("owner-1"),
                7L, 5001L, new ShopInventoryController.StockInRequest(1, "", " ")));
        assertThrows(NoSuchElementException.class, () -> controller.stockIn(principal("owner-1"),
                7L, 9999L, new ShopInventoryController.StockInRequest(1, "", "k3")));
    }

    @Test
    void movementsAreScopedToOwnedSkus() {
        inventory.stock.add(new ShopInventoryReader.StockRow(5001L, 5001L, 7L, "保温杯",
                "PUBLISHED", 10, 0, 0, 0, 0, 10, 1));
        inventory.movements.add(new ShopInventoryReader.MovementRow(1L, "STOCK_IN", 5001L, 5,
                "stock-1", null, Instant.parse("2026-12-18T00:00:00Z").toString()));
        var rows = controller.movements(principal("owner-1"), 7L, 5001L, 100).getBody();
        assertEquals(1, rows.size());
        assertThrows(NoSuchElementException.class,
                () -> controller.movements(principal("owner-1"), 7L, 9999L, 100));
    }

    static final class InMemoryInventory implements ShopInventoryReader {
        final List<StockRow> stock = new ArrayList<>();
        final List<MovementRow> movements = new ArrayList<>();

        @Override
        public List<StockRow> stockForShop(long shopId) {
            return stock.stream().filter(row -> row.shopId() == shopId).toList();
        }

        @Override
        public Optional<StockRow> stockForSku(long shopId, long skuId) {
            return stock.stream().filter(row -> row.shopId() == shopId && row.skuId() == skuId)
                    .findFirst();
        }

        @Override
        public List<MovementRow> movements(long shopId, long skuId, int limit) {
            return movements.stream().filter(row -> row.skuId() == skuId).toList();
        }
    }

    static final class InMemoryWriter implements ShopStockWriter {
        int calls;

        @Override
        public void stockIn(long skuId, long quantity, String reason, String idemKey) {
            calls += 1;
        }
    }

    static final class InMemoryMembershipRepository
            implements com.frostloom.market.merchant.ShopMembershipRepository {
        @Override
        public Optional<com.frostloom.market.account.ShopMembership> find(String subjectId,
                long shopId) {
            if (subjectId.equals("owner-1") && shopId == 7L) {
                return Optional.of(new com.frostloom.market.account.ShopMembership(
                        subjectId, shopId, "OWNER"));
            }
            return Optional.empty();
        }
    }
}
