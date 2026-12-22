package com.frostloom.market.edge.catalog;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.catalog.CatalogRepository;
import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.Product;
import com.frostloom.market.catalog.ProductApplicationService;
import com.frostloom.market.catalog.ProductStatus;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.pricing.PriceBook;
import com.frostloom.market.pricing.PriceRepository;
import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The merchant's product endpoints.
 *
 * <p>Drafting is guarded by shop membership (resolved from the subject), review
 * by the platform-operator role. Neither reads the request body for an actor:
 * the body names the shop being acted on, and the verified principal is who is
 * acting.
 *
 * <p>Each test names the production change that would make it fail.
 */
class ProductControllerTest {

    private final InMemoryCatalog catalog = new InMemoryCatalog();
    private final InMemoryPrices prices = new InMemoryPrices();
    private final ProductApplicationService service =
            new ProductApplicationService(catalog, prices);
    private final ProductController controller =
            new ProductController(service, new PriceBook(prices));

    private static PrincipalContext principal(String subject, String... roles) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of(roles), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    /**
     * Fails if a draft is created for a shop the subject does not run. The
     * service checks membership; the controller must pass the verified subject,
     * not one from the body.
     */
    @Test
    void aDraftNeedsShopMembership() {
        catalog.grant("owner-1", 7L);

        assertThrows(ForbiddenException.class, () -> controller.create(
                principal("outsider", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, "owner-1")));
        assertEquals(0, catalog.countProductsFor(7L));
    }

    /**
     * Fails if the draft's price is not published with it. A product with no
     * price is not an offer, so a merchant who created a product with a price
     * must be able to sell it once published.
     */
    @Test
    void aDraftPublishesItsPrice() {
        catalog.grant("owner-1", 7L);

        ProductController.ProductView view = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody();

        assertEquals(1990L, view.priceCents());
        assertEquals("DRAFT", view.status());
        assertEquals(1L, prices.currentVersion(view.productId()));
    }

    /**
     * Fails if the view a command answers with reports a price the store does
     * not hold. A merchant who creates a product at 19.90 and then submits it
     * must still see 19.90 — the number the buyer will be charged — not a
     * placeholder. A fake that echoes the request body hides this; the store is
     * what the screen is reading.
     */
    @Test
    void aStoredProductAnswersWithItsStoredPrice() {
        catalog.grant("owner-1", 7L);
        long id = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody().productId();

        ProductController.ProductView submitted = controller.submit(
                principal("owner-1", "merchant-user"), id,
                new ProductController.VersionRequest(1L)).getBody();

        assertEquals(1990L, submitted.priceCents());
        assertEquals(1L, submitted.priceVersion());
    }

    /** A draft keeps the images and attributes a merchant saved with it. */
    @Test
    void aDraftKeepsItsImagesAndAttributes() {
        catalog.grant("owner-1", 7L);

        ProductController.ProductView view = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null,
                        List.of("https://cdn.example/cup.png", "/assets/cup-2.png"),
                        Map.of("材质", "304 不锈钢"))).getBody();

        assertEquals(List.of("https://cdn.example/cup.png", "/assets/cup-2.png"), view.images());
        assertEquals(Map.of("材质", "304 不锈钢"), view.attributes());
    }

    /**
     * Fails if a merchant cannot see the products their shop already has. The
     * console creates a draft and then loses it on reload, so the merchant has
     * no way back to a product waiting for review.
     */
    @Test
    void aMemberListsTheShopsProductsWithTheirPrices() {
        catalog.grant("owner-1", 7L);
        long cup = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody().productId();
        long key = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "机械键盘", "", 29900L, false,
                        null, null, null)).getBody().productId();

        List<ProductController.ProductView> listed =
                controller.list(principal("owner-1", "merchant-user"), 7L).getBody();

        assertEquals(2, listed.size());
        Map<Long, ProductController.ProductView> byId = new HashMap<>();
        listed.forEach(view -> byId.put(view.productId(), view));
        assertEquals(1990L, byId.get(cup).priceCents());
        assertEquals(29900L, byId.get(key).priceCents());
        assertEquals(1L, byId.get(cup).priceVersion());
        assertEquals("DRAFT", byId.get(cup).status());
    }

    /**
     * Fails if any token can list another shop's catalog. A shop's drafts are
     * its unannounced offers; the shop id is in the query, so it is not a
     * secret, and membership is the only thing that makes it the caller's.
     */
    @Test
    void aListingNeedsShopMembership() {
        catalog.grant("owner-1", 7L);
        controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null));

        assertThrows(ForbiddenException.class,
                () -> controller.list(principal("outsider", "merchant-user"), 7L));
    }

    /**
     * Fails if an AI draft is created without its kind or plan. The service
     * refuses a mismatched pair; the controller must pass both through.
     */
    @Test
    void anAiDraftCarriesItsKindAndPlan() {
        catalog.grant("owner-1", 7L);

        ProductController.ProductView view = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "AI 充值", "100 元", 9900L, true,
                        "plan-topup-100", "CREDIT", null)).getBody();

        Product stored = catalog.findById(view.productId()).orElseThrow();
        assertEquals(EntitlementKind.CREDIT, stored.entitlementKind());
        assertEquals("plan-topup-100", stored.entitlementPlanRef());
        assertEquals("100 元", view.spec());
        assertEquals(true, view.aiProduct());
        assertEquals("CREDIT", view.entitlementKind());
        assertEquals("plan-topup-100", view.entitlementPlanRef());
    }

    /**
     * Fails if review is open to anyone with a token. Publishing is the
     * platform's decision, and the role is what says so.
     */
    @Test
    void reviewNeedsThePlatformOperatorRole() {
        catalog.grant("owner-1", 7L);
        long id = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody().productId();
        controller.submit(principal("owner-1", "merchant-user"), id,
                new ProductController.VersionRequest(1L));

        assertThrows(ForbiddenException.class, () -> controller.review(
                principal("owner-1", "merchant-user"), id,
                new ProductController.ReviewRequest("APPROVE", 2L)));
        assertEquals(ProductStatus.PENDING_REVIEW,
                catalog.findById(id).orElseThrow().status());
    }

    /** Fails if a missing or unknown review decision reaches the enum as a 500. */
    @Test
    void reviewRejectsAMissingOrUnknownDecision() {
        catalog.grant("owner-1", 7L);
        long id = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody().productId();
        controller.submit(principal("owner-1", "merchant-user"), id,
                new ProductController.VersionRequest(1L));

        assertThrows(IllegalArgumentException.class, () -> controller.review(
                principal("operator-1", "platform-operator"), id,
                new ProductController.ReviewRequest(null, 2L)));
        assertThrows(IllegalArgumentException.class, () -> controller.review(
                principal("operator-1", "platform-operator"), id,
                new ProductController.ReviewRequest("MAYBE", 2L)));
    }

    /**
     * Fails if an operator can publish without naming the version they saw. Two
     * reviewers on one screen must not both approve.
     */
    @Test
    void anOperatorPublishesAtTheVersionTheySaw() {
        catalog.grant("owner-1", 7L);
        long id = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody().productId();
        controller.submit(principal("owner-1", "merchant-user"), id,
                new ProductController.VersionRequest(1L));

        ProductController.ProductView published = controller.review(
                principal("operator-1", "platform-operator"), id,
                new ProductController.ReviewRequest("APPROVE", 2L)).getBody();

        assertEquals("PUBLISHED", published.status());
        assertEquals(3L, published.version());
    }

    /**
     * Fails if anyone who can read a product id can push it into review.
     *
     * <p>Submission is the merchant's act. The id is not a secret and the
     * review queue is shared, so without the membership check a member of one
     * shop could submit another shop's draft — the operator would then be
     * reviewing a product its own merchant never offered.
     */
    @Test
    void aSubmitNeedsShopMembership() {
        catalog.grant("owner-1", 7L);
        long id = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody().productId();

        assertThrows(ForbiddenException.class, () -> controller.submit(
                principal("outsider", "merchant-user"), id,
                new ProductController.VersionRequest(1L)));
        assertEquals(ProductStatus.DRAFT, catalog.findById(id).orElseThrow().status());
    }

    /**
     * Fails if a member of another shop can reprice this one's product. A price
     * is the merchant's own number; the membership check is what makes the shop
     * in the product row the authority, not the caller.
     */
    @Test
    void aPriceChangeNeedsShopMembership() {
        catalog.grant("owner-1", 7L);
        long id = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody().productId();

        assertThrows(ForbiddenException.class, () -> controller.publishPrice(
                principal("outsider", "merchant-user"),
                new ProductController.PriceRequest(id, 990L, 1L)));
        assertEquals(1990L, prices.priceOf(id).orElseThrow());
    }

    /**
     * Fails if the merchant cannot publish a new price at all, or if the new
     * version is not what the price book assigned. The version the caller read
     * is the concurrency control: two screens editing one price must not both
     * win, and the response must name the version the next edit has to use.
     */
    @Test
    void aMemberRepricesAtTheVersionTheySaw() {
        catalog.grant("owner-1", 7L);
        long id = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody().productId();

        ProductController.PriceView published = controller.publishPrice(
                principal("owner-1", "merchant-user"),
                new ProductController.PriceRequest(id, 1790L, 1L)).getBody();

        assertEquals(id, published.skuId());
        assertEquals(1790L, published.priceCents());
        assertEquals(2L, published.priceVersion());
        assertEquals(1790L, prices.priceOf(id).orElseThrow());
    }

    /**
     * Fails if a stale screen overwrites a newer price. The second publisher
     * named version 1, which the first one already moved past.
     */
    @Test
    void aStalePriceVersionLoses() {
        catalog.grant("owner-1", 7L);
        long id = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody().productId();
        controller.publishPrice(principal("owner-1", "merchant-user"),
                new ProductController.PriceRequest(id, 1790L, 1L));

        assertThrows(com.frostloom.market.merchant.OptimisticLockException.class,
                () -> controller.publishPrice(principal("owner-1", "merchant-user"),
                        new ProductController.PriceRequest(id, 990L, 1L)));
        assertEquals(1790L, prices.priceOf(id).orElseThrow());
    }

    /** Fails if an operator cannot draft a product on a shop's behalf. */
    @Test
    void anOperatorCreatesADraftOnBehalfOfAShop() {
        catalog.grant("owner-1", 7L);

        ProductController.ProductView view = controller.create(principal("ops-1", "platform-operator"),
                new ProductController.CreateProductRequest(7L, "运营代建", "礼盒", 2990L, false,
                        null, null, null)).getBody();

        assertEquals(7L, view.shopId());
        assertEquals("DRAFT", view.status());
        assertEquals(2990L, view.priceCents());
    }

    /** Fails if an operator can draft for a shop that does not exist. */
    @Test
    void anOperatorDraftNeedsAnExistingShop() {
        catalog.grant("owner-1", 7L);
        assertThrows(java.util.NoSuchElementException.class, () -> controller.create(
                principal("ops-1", "platform-operator"),
                new ProductController.CreateProductRequest(999L, "无店铺", "", 1000L, false,
                        null, null, null)));
    }

    /** Fails if operators have no way to discover products waiting for review. */
    @Test
    void anOperatorReadsThePendingReviewQueue() {
        catalog.grant("owner-1", 7L);
        long submitted = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "保温杯", "500ml", 1990L, false,
                        null, null, null)).getBody().productId();
        controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "草稿", "", 1000L, false,
                        null, null, null));
        controller.submit(principal("owner-1", "merchant-user"), submitted,
                new ProductController.VersionRequest(1L));

        List<ProductController.ProductView> queue =
                controller.reviewQueue(principal("operator-1", "platform-operator")).getBody();

        assertEquals(1, queue.size());
        assertEquals(submitted, queue.getFirst().productId());
        assertEquals("PENDING_REVIEW", queue.getFirst().status());
        assertEquals(1990L, queue.getFirst().priceCents());
    }

    /** Fails if any signed-in buyer can read the shared review queue. */
    @Test
    void theReviewQueueNeedsThePlatformOperatorRole() {
        assertThrows(ForbiddenException.class,
                () -> controller.reviewQueue(principal("buyer-1", "customer")));
    }

    /** Operators see category totals and can filter products by category, status and keyword. */
    @Test
    void anOperatorReadsCategoryTotalsAndFiltersTheOperationsView() {
        catalog.grant("owner-1", 7L);
        catalog.grant("owner-1", 8L);
        long lamp = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(7L, "蘑菇桌灯", "燕麦白", 19900L, false,
                        null, null, null, List.of(), Map.of(), "家居")).getBody().productId();
        long keyboard = controller.create(principal("owner-1", "merchant-user"),
                new ProductController.CreateProductRequest(8L, "机械键盘", "87 键", 29900L, false,
                        null, null, null, List.of(), Map.of(), "数码")).getBody().productId();
        controller.submit(principal("owner-1", "merchant-user"), lamp,
                new ProductController.VersionRequest(1L));
        controller.review(principal("operator-1", "platform-operator"), lamp,
                new ProductController.ReviewRequest("APPROVE", 2L));

        ProductController.OperationsView all = controller.operations(
                principal("operator-1", "platform-operator"), null, null, null).getBody();

        assertEquals(2, all.total());
        assertEquals(2, all.categories().size());
        ProductController.CategorySummary home = all.categories().stream()
                .filter(row -> row.category().equals("家居")).findFirst().orElseThrow();
        assertEquals(1, home.total());
        assertEquals(1, home.published());
        ProductController.CategorySummary digital = all.categories().stream()
                .filter(row -> row.category().equals("数码")).findFirst().orElseThrow();
        assertEquals(1, digital.draft());

        ProductController.OperationsView filtered = controller.operations(
                principal("operator-1", "platform-operator"), "数码", "DRAFT", "键盘").getBody();
        assertEquals(1, filtered.total());
        assertEquals(keyboard, filtered.products().getFirst().productId());
        assertEquals("数码", filtered.products().getFirst().category());
        ProductController.OperationsView published = controller.operations(
                principal("operator-1", "platform-operator"), "家居", "PUBLISHED", null).getBody();
        assertEquals(lamp, published.products().getFirst().productId());
        assertThrows(IllegalArgumentException.class, () -> controller.operations(
                principal("operator-1", "platform-operator"), null, "UNKNOWN", null));
    }

    /** Category operations view is an operator surface. */
    @Test
    void theOperationsViewNeedsThePlatformOperatorRole() {
        assertThrows(ForbiddenException.class,
                () -> controller.operations(principal("buyer-1", "customer"), null, null, null));
    }

    // ---- fakes ----

    static final class InMemoryCatalog implements CatalogRepository {
        private final Map<Long, Product> products = new HashMap<>();
        private final Map<Long, java.util.Set<String>> members = new HashMap<>();
        private long nextId = 1;

        void grant(String subjectId, long shopId) {
            members.computeIfAbsent(shopId, k -> new java.util.HashSet<>()).add(subjectId);
        }

        @Override
        public boolean isMember(String subjectId, long shopId) {
            return members.getOrDefault(shopId, java.util.Set.of()).contains(subjectId);
        }

        @Override
        public boolean shopExists(long shopId) {
            return members.getOrDefault(shopId, java.util.Set.of()).size() > 0
                    || products.values().stream().anyMatch(p -> p.shopId() == shopId);
        }

        @Override
        public Product save(Product product) {
            Product stored = product.id() == 0
                    ? new Product(nextId++, product.shopId(), product.name(), product.spec(),
                            product.aiProduct(), product.entitlementPlanRef(),
                            product.entitlementKind(), product.status(), product.version(), product.images(), product.attributes(),
                            product.category())
                    : product;
            products.put(stored.id(), stored);
            return stored;
        }

        @Override
        public Optional<Product> findById(long id) {
            return Optional.ofNullable(products.get(id));
        }

        @Override
        public int countProductsFor(long shopId) {
            return (int) products.values().stream().filter(p -> p.shopId() == shopId).count();
        }

        @Override
        public List<Product> findByShop(long shopId) {
            return products.values().stream().filter(p -> p.shopId() == shopId).toList();
        }

        @Override
        public List<Product> findByStatus(ProductStatus status) {
            return products.values().stream().filter(p -> p.status() == status).toList();
        }

        @Override
        public List<Product> findAll() {
            return products.values().stream()
                    .sorted(java.util.Comparator.comparingLong(Product::id)).toList();
        }

        @Override
        public Optional<SellableOfferSnapshot> sellableOffer(long productId, long skuId) {
            return Optional.empty();
        }
    }

    static final class InMemoryPrices implements PriceRepository {
        private final Map<Long, java.util.NavigableMap<Long, Long>> versions = new HashMap<>();

        @Override
        public long currentVersion(long skuId) {
            var rows = versions.get(skuId);
            return rows == null || rows.isEmpty() ? 0L : rows.lastKey();
        }

        @Override
        public long publish(long skuId, long priceCents, long expectedVersion) {
            long current = currentVersion(skuId);
            if (current != expectedVersion) {
                throw new com.frostloom.market.merchant.OptimisticLockException(
                        "sku " + skuId + " is at price version " + current);
            }
            versions.computeIfAbsent(skuId, k -> new java.util.TreeMap<>()).put(current + 1, priceCents);
            return current + 1;
        }

        @Override
        public Optional<Long> priceOf(long skuId) {
            var rows = versions.get(skuId);
            return rows == null || rows.isEmpty() ? Optional.empty()
                    : Optional.of(rows.lastEntry().getValue());
        }
    }
}
