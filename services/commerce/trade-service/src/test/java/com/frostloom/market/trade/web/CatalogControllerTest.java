package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.OfferReader;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/** The catalogue list filters, search, sort, paging and detail view. */
class CatalogControllerTest {

    private static final PrincipalContext BUYER =
            new PrincipalContext("buyer-1", "https://issuer.example/realms/my-market",
                    List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);

    private final CatalogController controller = new CatalogController(new FakeOffers());

    @Test
    void theListReturnsTheEnrichedOfferShape() {
        List<CatalogController.ProductView> rows =
                controller.list(BUYER, null, null, null, null, null, null, null).getBody();

        assertEquals(3, rows.size());
        CatalogController.ProductView first = rows.get(0);
        assertEquals(5001L, first.productId());
        assertEquals("店铺 A", first.shopName());
        assertEquals("500ml", first.spec());
        assertEquals("数码", first.category());
        assertEquals("NONE", first.entitlementKind());
        assertEquals("", first.entitlementPlanRef());
        assertEquals(1990L, first.priceCents());
        assertEquals(1L, first.priceVersion());
        assertEquals(9L, first.availableStock());
        assertEquals(2L, first.productVersion());
    }

    @Test
    void searchShopFilterAndKindFilterNarrowTheList() {
        assertEquals(List.of(5003L), ids(controller.list(BUYER, "积分", null, null, null, null, null, null)));
        assertEquals(List.of(5010L), ids(controller.list(BUYER, null, 9L, null, null, null, null, null)));
        assertEquals(List.of(5003L), ids(controller.list(BUYER, null, null, null, "CREDIT", null, null, null)));
        assertEquals(List.of(5001L, 5010L),
                ids(controller.list(BUYER, null, null, null, "NONE", null, null, null)));
        assertEquals(List.of(5003L),
                ids(controller.list(BUYER, null, null, "AI 权益", null, null, null, null)));
        assertEquals(List.of(5003L),
                ids(controller.list(BUYER, "AI 权益", null, null, null, null, null, null)));
    }

    @Test
    void sortAndPagingKeepTheTotalCountHeader() {
        var response = controller.list(BUYER, null, null, null, null, "price_desc", 2, 1);

        assertEquals("3", response.getHeaders().getFirst("X-Total-Count"));
        assertEquals(List.of(5001L, 5003L), ids(response.getBody()));
        assertEquals(List.of(5010L, 5001L, 5003L),
                ids(controller.list(BUYER, null, null, null, null, "price_desc", null, null).getBody()));
        assertEquals(List.of(5010L),
                ids(controller.list(BUYER, null, null, null, null, "newest", 1, null).getBody()));
    }

    @Test
    void detailReadsOneOfferAndMissingOrDraftIsNotFound() {
        CatalogController.ProductView detail = controller.detail(5003L).getBody();

        assertEquals("AI 积分包", detail.name());
        assertEquals("CREDIT", detail.entitlementKind());
        assertEquals("plan-credit-1000", detail.entitlementPlanRef());
        assertEquals(990L, detail.priceCents());
        assertEquals(List.of("/assets/credit-1.png", "https://cdn.example/credit-2.png"),
                detail.images());
        assertEquals(Map.of("面额", "1000 积分", "有效期", "12 个月"), detail.attributes());
        assertThrows(NoSuchElementException.class, () -> controller.detail(5002L));
        assertThrows(IllegalArgumentException.class, () -> controller.detail(0L));
    }

    @Test
    void malformedFiltersAreBadRequests() {
        assertThrows(IllegalArgumentException.class,
                () -> controller.list(BUYER, null, null, null, "UNKNOWN", null, null, null));
        assertThrows(IllegalArgumentException.class,
                () -> controller.list(BUYER, null, null, null, null, "unknown", null, null));
        assertThrows(IllegalArgumentException.class,
                () -> controller.list(BUYER, null, null, null, null, null, 0, null));
        assertThrows(IllegalArgumentException.class,
                () -> controller.list(BUYER, null, null, null, null, null, null, -1));
        assertThrows(IllegalArgumentException.class,
                () -> controller.list(BUYER, null, 0L, null, null, null, null, null));
        assertThrows(IllegalArgumentException.class,
                () -> controller.list(BUYER, null, null, "x".repeat(33), null, null, null, null));
    }

    private static List<Long> ids(
            org.springframework.http.ResponseEntity<List<CatalogController.ProductView>> response) {
        return ids(response.getBody());
    }

    private static List<Long> ids(List<CatalogController.ProductView> rows) {
        return rows.stream().map(CatalogController.ProductView::productId).toList();
    }

    static final class FakeOffers implements OfferReader {
        private final List<CatalogueEntry> entries = List.of(
                new CatalogueEntry(5001L, 5001L, 7L, 70L, "店铺 A", "机械键盘", "500ml", false,
                        EntitlementKind.NONE, null, 1990L, 1L, 9L, 2L, List.of(), Map.of(),
                        "数码"),
                new CatalogueEntry(5003L, 5003L, 7L, 70L, "店铺 A", "AI 积分包", "1000 积分", true,
                        EntitlementKind.CREDIT, "plan-credit-1000", 990L, 2L, 0L, 1L,
                        List.of("/assets/credit-1.png", "https://cdn.example/credit-2.png"),
                        Map.of("面额", "1000 积分", "有效期", "12 个月"), "AI 权益"),
                new CatalogueEntry(5010L, 5010L, 9L, 90L, "店铺 B", "保温杯", "1L", false,
                        EntitlementKind.NONE, null, 5000L, 1L, 4L, 1L, List.of(), Map.of(),
                        "家居"));

        @Override
        public Optional<com.frostloom.market.catalog.SellableOfferSnapshot> offerFor(long skuId) {
            return Optional.empty();
        }

        @Override
        public List<CatalogueEntry> sellable() {
            return entries;
        }

        @Override
        public Optional<CatalogueEntry> sellable(long productId) {
            return entries.stream().filter(e -> e.productId() == productId).findFirst();
        }
    }
}
