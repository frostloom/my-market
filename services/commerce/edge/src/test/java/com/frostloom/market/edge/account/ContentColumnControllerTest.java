package com.frostloom.market.edge.account;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.catalog.CatalogRepository;
import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.Product;
import com.frostloom.market.catalog.ProductStatus;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.content.ContentColumnRepository;
import com.frostloom.market.content.ContentProductReader;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;

class ContentColumnControllerTest {

    private final InMemoryColumns columns = new InMemoryColumns();
    private final FakeProducts products = new FakeProducts();
    private final InMemoryCatalog catalog = new InMemoryCatalog();
    private final ContentColumnController controller =
            new ContentColumnController(columns, products, catalog);

    private static PrincipalContext principal(String subject, String... roles) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of(roles), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    @Test
    void onlyOperatorsManageColumns() {
        assertThrows(ForbiddenException.class, () -> controller.adminColumns(
                principal("buyer-1", "customer")));
        assertThrows(ForbiddenException.class, () -> controller.create(
                principal("buyer-1", "customer"),
                new ContentColumnController.CreateColumnRequest("首页精选", "home", "", 0, "DRAFT")));
    }

    @Test
    void operatorPublishesColumnAndBuyerSeesOnlyPublishedProducts() {
        catalog.put(new Product(10L, 7L, "保温杯", "", false, null, EntitlementKind.NONE,
                ProductStatus.PUBLISHED, 1L));
        var created = controller.create(principal("ops-1", "platform-operator"),
                new ContentColumnController.CreateColumnRequest("首页精选", "home-featured",
                        "每日推荐", 1, "DRAFT")).getBody();
        assertEquals("DRAFT", created.status());
        assertEquals(List.of(), controller.publishedColumns().getBody());

        controller.assign(principal("ops-1", "platform-operator"), created.columnId(),
                new ContentColumnController.AssignRequest(10L, 0));
        controller.status(principal("ops-1", "platform-operator"), created.columnId(),
                new ContentColumnController.StatusRequest("PUBLISHED", 1L));

        var published = controller.publishedColumns().getBody();
        assertEquals(1, published.size());
        assertEquals("首页精选", published.getFirst().name());
        assertEquals("商品 10", published.getFirst().products().getFirst().name());

        assertThrows(NoSuchElementException.class, () -> controller.assign(
                principal("ops-1", "platform-operator"), created.columnId(),
                new ContentColumnController.AssignRequest(999L, 0)));
        assertThrows(OptimisticLockException.class, () -> controller.status(
                principal("ops-1", "platform-operator"), created.columnId(),
                new ContentColumnController.StatusRequest("HIDDEN", 1L)));
    }

    @Test
    void productAssignmentsAreOrderedAndRemovable() {
        catalog.put(new Product(10L, 7L, "保温杯", "", false, null, EntitlementKind.NONE,
                ProductStatus.PUBLISHED, 1L));
        catalog.put(new Product(11L, 7L, "键盘", "", false, null, EntitlementKind.NONE,
                ProductStatus.PUBLISHED, 1L));
        long id = controller.create(principal("ops-1", "platform-operator"),
                new ContentColumnController.CreateColumnRequest("推荐", "recommend", "", 0, "DRAFT"))
                .getBody().columnId();
        controller.assign(principal("ops-1", "platform-operator"), id,
                new ContentColumnController.AssignRequest(11L, 0));
        controller.assign(principal("ops-1", "platform-operator"), id,
                new ContentColumnController.AssignRequest(10L, 0));
        assertEquals(List.of(10L, 11L), columns.productIds(id));

        controller.remove(principal("ops-1", "platform-operator"), id, 10L);
        assertEquals(List.of(11L), columns.productIds(id));
    }

    static final class InMemoryColumns implements ContentColumnRepository {
        final Map<Long, Column> columns = new LinkedHashMap<>();
        final Map<Long, List<Long>> products = new LinkedHashMap<>();
        final Map<Long, Integer> positions = new LinkedHashMap<>();
        long nextId = 1;

        @Override
        public List<Column> columns(boolean publishedOnly) {
            return columns.values().stream()
                    .filter(column -> !publishedOnly || column.status().equals("PUBLISHED"))
                    .sorted(java.util.Comparator.comparingInt(Column::position)
                            .thenComparingLong(Column::columnId))
                    .toList();
        }

        @Override
        public Optional<Column> find(long columnId) {
            return Optional.ofNullable(columns.get(columnId));
        }

        @Override
        public Column create(CreateColumn command) {
            Column column = new Column(nextId++, command.name(), command.slug(),
                    command.description(), command.position(), command.status(), 1L);
            columns.put(column.columnId(), column);
            products.put(column.columnId(), new ArrayList<>());
            return column;
        }

        @Override
        public Column update(long columnId, UpdateColumn command, long expectedVersion) {
            Column current = find(columnId).orElseThrow();
            if (current.version() != expectedVersion) {
                throw new OptimisticLockException("stale");
            }
            Column updated = new Column(columnId, command.name(), command.slug(),
                    command.description(), command.position(), current.status(),
                    current.version() + 1);
            columns.put(columnId, updated);
            return updated;
        }

        @Override
        public Column changeStatus(long columnId, String status, long expectedVersion) {
            Column current = find(columnId).orElseThrow();
            if (current.version() != expectedVersion) {
                throw new OptimisticLockException("stale");
            }
            Column updated = new Column(columnId, current.name(), current.slug(),
                    current.description(), current.position(), status, current.version() + 1);
            columns.put(columnId, updated);
            return updated;
        }

        @Override
        public Column assignProduct(long columnId, long productId, int position) {
            Column column = find(columnId).orElseThrow();
            products.computeIfAbsent(columnId, key -> new ArrayList<>());
            if (!products.get(columnId).contains(productId)) {
                products.get(columnId).add(productId);
            }
            positions.put(productId, position);
            products.get(columnId).sort(java.util.Comparator
                    .comparingInt((Long id) -> positions.getOrDefault(id, 0))
                    .thenComparingLong(id -> id));
            return column;
        }

        @Override
        public void removeProduct(long columnId, long productId) {
            products.getOrDefault(columnId, new ArrayList<>()).remove(productId);
        }

        @Override
        public List<Long> productIds(long columnId) {
            return List.copyOf(products.getOrDefault(columnId, List.of()));
        }
    }

    static final class FakeProducts implements ContentProductReader {
        @Override
        public List<ProductCard> cards(List<Long> productIds) {
            return productIds.stream().map(id -> new ProductCard(id, 7L, 70L, "店铺",
                    "商品 " + id, "", false, "NONE", "", 1000L, 1L, 1L)).toList();
        }
    }

    static final class InMemoryCatalog implements CatalogRepository {
        final Map<Long, Product> products = new LinkedHashMap<>();

        void put(Product product) {
            products.put(product.id(), product);
        }

        @Override
        public boolean isMember(String subjectId, long shopId) {
            return false;
        }

        @Override
        public boolean shopExists(long shopId) {
            return true;
        }

        @Override
        public Product save(Product product) {
            products.put(product.id(), product);
            return product;
        }

        @Override
        public Optional<Product> findById(long id) {
            return Optional.ofNullable(products.get(id));
        }

        @Override
        public int countProductsFor(long shopId) {
            return 0;
        }

        @Override
        public List<Product> findByShop(long shopId) {
            return List.of();
        }

        @Override
        public List<Product> findByStatus(ProductStatus status) {
            return List.of();
        }

        @Override
        public List<Product> findAll() {
            return List.copyOf(products.values());
        }

        @Override
        public Optional<SellableOfferSnapshot> sellableOffer(long productId, long skuId) {
            return Optional.empty();
        }
    }
}
