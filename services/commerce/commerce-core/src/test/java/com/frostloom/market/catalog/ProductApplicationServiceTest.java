package com.frostloom.market.catalog;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.pricing.PriceBook;
import com.frostloom.market.pricing.PriceRepository;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * Product drafting, submission, review and price publishing.
 *
 * <p>Each test names the production change that would make it fail.
 */
class ProductApplicationServiceTest {

    private final InMemoryCatalog catalog = new InMemoryCatalog();
    private final InMemoryPrices prices = new InMemoryPrices();
    private final ProductApplicationService service = new ProductApplicationService(catalog, prices);
    private final PriceBook priceBook = new PriceBook(prices);

    private static final long SHOP = 7L;
    private static final ProductDraftCommand DRAFT =
            new ProductDraftCommand("保温杯", "500ml", false, null, EntitlementKind.NONE);
    private static final ProductDraftCommand AI_CREDIT =
            new ProductDraftCommand("AI 充值", "100 元", true, "plan-topup-100", EntitlementKind.CREDIT);

    /** Rejects unsafe image URLs, too many images and oversized attribute keys. */
    @Test
    void productDetailsRejectUnsafeMediaAndOversizedAttributes() {
        assertThrows(IllegalArgumentException.class,
                () -> new ProductDraftCommand("保温杯", "", false, null, EntitlementKind.NONE,
                        List.of("javascript:alert(1)"), Map.of()));
        assertThrows(IllegalArgumentException.class,
                () -> new ProductDraftCommand("保温杯", "", false, null, EntitlementKind.NONE,
                        List.of("//evil.example/cup.png"), Map.of()));
        List<String> nine = new ArrayList<>(List.of(
                "/1.png", "/2.png", "/3.png", "/4.png", "/5.png", "/6.png", "/7.png", "/8.png"));
        nine.add("/9.png");
        assertThrows(IllegalArgumentException.class,
                () -> new ProductDraftCommand("保温杯", "", false, null, EntitlementKind.NONE,
                        nine, Map.of()));
        assertThrows(IllegalArgumentException.class,
                () -> new ProductDraftCommand("保温杯", "", false, null, EntitlementKind.NONE,
                        List.of(), Map.of("x".repeat(65), "v")));
    }

    /**
     * Fails if drafting stops checking shop membership: a subject who is not a
     * member could create products for a shop they do not run.
     */
    @Test
    void nonMemberCannotCreateDraft() {
        catalog.grantMembership("owner-1", SHOP);

        assertThrows(ForbiddenException.class,
                () -> service.createDraft("outsider", SHOP, DRAFT));
        assertEquals(0, catalog.countProductsFor(SHOP));
    }

    /**
     * Fails if an AI product is accepted without an entitlement plan reference.
     * An AI product is a promise to grant a Billing entitlement; without the
     * plan there is nothing to grant and the order would fail at fulfilment.
     */
    @Test
    void aiProductRequiresAnEntitlementPlan() {
        catalog.grantMembership("owner-1", SHOP);

        ProductDraftCommand aiWithoutPlan =
                new ProductDraftCommand("AI 月卡", "30 天", true, null, EntitlementKind.CREDIT);
        assertThrows(IllegalArgumentException.class,
                () -> service.createDraft("owner-1", SHOP, aiWithoutPlan));

        ProductDraftCommand aiWithPlan =
                new ProductDraftCommand("AI 月卡", "30 天", true, "plan-standard-monthly",
                        EntitlementKind.SUBSCRIPTION);
        assertTrue(service.createDraft("owner-1", SHOP, aiWithPlan) > 0);
    }

    /**
     * Fails if a subscription product is accepted with no plan. A monthly
     * subscription is activated against a Billing plan; without it there is
     * nothing to activate and the buyer would receive nothing.
     */
    @Test
    void subscriptionProductRequiresAnEntitlementPlan() {
        catalog.grantMembership("owner-1", SHOP);

        ProductDraftCommand subscriptionWithoutPlan =
                new ProductDraftCommand("AI 月卡", "30 天", true, null, EntitlementKind.SUBSCRIPTION);
        assertThrows(IllegalArgumentException.class,
                () -> service.createDraft("owner-1", SHOP, subscriptionWithoutPlan));
    }

    /**
     * Fails if the catalog forgets which kind of entitlement a product grants.
     * Trade reads the offer snapshot to split fulfilment groups; without the
     * kind a monthly card is indistinguishable from a one-off credit and is
     * fulfilled as one.
     */
    @Test
    void theSellableOfferCarriesTheEntitlementKind() {
        catalog.grantMembership("owner-1", SHOP);
        long id = service.createDraft("owner-1", SHOP,
                new ProductDraftCommand("AI 月卡", "30 天", true, "7", EntitlementKind.SUBSCRIPTION));
        service.submit(id, 1L);
        service.review(id, ReviewDecision.APPROVE, "operator-1", 2L);
        catalog.recordPrice(100L, 1990L);

        SellableOfferSnapshot offer = catalog.sellableOffer(id, 100L).orElseThrow();

        assertEquals(EntitlementKind.SUBSCRIPTION, offer.entitlementKind());
        assertEquals("7", offer.entitlementPlanRef());
    }

    /**
     * Fails if review is not gated on the expected version. Two reviewers on
     * the same screen must not both approve and both publish.
     */
    @Test
    void reviewRejectsAStaleVersion() {
        catalog.grantMembership("owner-1", SHOP);
        long id = service.createDraft("owner-1", SHOP, DRAFT);
        service.submit(id, 1L);

        service.review(id, ReviewDecision.APPROVE, "operator-1", 2L);

        assertThrows(com.frostloom.market.merchant.OptimisticLockException.class,
                () -> service.review(id, ReviewDecision.APPROVE, "operator-1", 2L));
    }

    /**
     * Fails if a draft can be submitted twice: the second submit would move an
     * already-pending product and lose the reviewer's queue position.
     */
    @Test
    void onlyADraftCanBeSubmitted() {
        catalog.grantMembership("owner-1", SHOP);
        long id = service.createDraft("owner-1", SHOP, DRAFT);
        service.submit(id, 1L);

        assertThrows(IllegalStateException.class, () -> service.submit(id, 2L));
    }

    /**
     * Fails if a price is published without the version the publisher read.
     * Concurrent price edits would otherwise silently overwrite each other and
     * the last writer would win with no record of the conflict.
     */
    @Test
    void publishRejectsAStalePriceVersion() {
        long version = priceBook.publish(100L, new Money(1990L), 0L);
        assertEquals(1L, version);

        assertThrows(com.frostloom.market.merchant.OptimisticLockException.class,
                () -> priceBook.publish(100L, new Money(2990L), 0L));
    }

    /**
     * Fails if an unpublished or delisted product is still sellable. Trade asks
     * the catalog for a snapshot before reserving stock; a product that is not
     * published must return none.
     */
    @Test
    void onlyPublishedProductsYieldASellableOffer() {
        catalog.grantMembership("owner-1", SHOP);
        long id = service.createDraft("owner-1", SHOP, AI_CREDIT);

        assertFalse(catalog.sellableOffer(id, 100L).isPresent(),
                "a draft must not be sellable");

        service.submit(id, 1L);
        service.review(id, ReviewDecision.APPROVE, "operator-1", 2L);
        priceBook.publish(100L, new Money(1990L), 0L);
        catalog.recordPrice(100L, 1990L);

        Optional<SellableOfferSnapshot> offer = catalog.sellableOffer(id, 100L);
        assertTrue(offer.isPresent(), "a published product with a price must be sellable");
        assertEquals(1990L, offer.orElseThrow().priceCents());
    }

    /**
     * Fails if a member cannot see what their shop already has. The merchant
     * console reloads and re-reads; without this the draft they just made is
     * unreachable.
     */
    @Test
    void aMemberListsTheShopsProducts() {
        catalog.grantMembership("owner-1", SHOP);
        long first = service.createDraft("owner-1", SHOP, DRAFT);
        long second = service.createDraft("owner-1", SHOP, AI_CREDIT);

        List<Product> mine = service.myProducts("owner-1", SHOP);

        assertEquals(2, mine.size());
        assertEquals(List.of(first, second).stream().sorted().toList(),
                mine.stream().map(Product::id).sorted().toList());
    }

    /**
     * Fails if the listing is not scoped to the caller's shop: a draft is an
     * unannounced offer, and one shop's drafts are not another's business.
     */
    @Test
    void aListingIsScopedToTheShop() {
        catalog.grantMembership("owner-1", SHOP);
        catalog.grantMembership("owner-1", 8L);
        service.createDraft("owner-1", SHOP, DRAFT);
        service.createDraft("owner-1", 8L, DRAFT);

        assertEquals(1, service.myProducts("owner-1", SHOP).size());
        assertEquals(1, service.myProducts("owner-1", 8L).size());
    }

    /** Draft creation and edits keep the category; surrounding whitespace is trimmed. */
    @Test
    void aDraftKeepsItsCategoryAcrossEditAndReview() {
        catalog.grantMembership("owner-1", SHOP);
        long id = service.createDraft("owner-1", SHOP,
                new ProductDraftCommand("桌灯", "燕麦白", false, null, EntitlementKind.NONE,
                        List.of(), Map.of(), " 家居 "));
        assertEquals("家居", service.find(id).category());

        service.updateDraft("owner-1", id, 1L,
                new ProductDraftCommand("桌灯", "燕麦白", false, null, EntitlementKind.NONE,
                        List.of(), Map.of(), "数码"));
        assertEquals("数码", service.find(id).category());

        service.submit(id, 2L);
        assertEquals("数码", service.find(id).category());
        service.review(id, ReviewDecision.APPROVE, "operator-1", 3L);
        assertEquals("数码", service.find(id).category());
        assertEquals(1, service.allProducts().size());
    }

    /**
     * Fails if a non-member can read a shop's catalog. The shop id is in the
     * query and is not a secret; membership is what makes it the caller's.
     */
    @Test
    void aNonMemberCannotListTheShop() {
        catalog.grantMembership("owner-1", SHOP);
        service.createDraft("owner-1", SHOP, DRAFT);

        assertThrows(ForbiddenException.class, () -> service.myProducts("outsider", SHOP));
    }

    static final class InMemoryCatalog implements CatalogRepository {
        private final Map<Long, Product> products = new HashMap<>();
        private final Map<Long, java.util.Set<String>> members = new HashMap<>();
        private final Map<Long, Long> prices = new HashMap<>();
        private long nextId = 1;

        void grantMembership(String subjectId, long shopId) {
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
                            product.aiProduct(), product.entitlementPlanRef(), product.entitlementKind(),
                            product.status(), product.version(), product.images(), product.attributes(),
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

        void recordPrice(long skuId, long priceCents) {
            prices.put(skuId, priceCents);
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
            Product product = products.get(productId);
            if (product == null || product.status() != ProductStatus.PUBLISHED) {
                return Optional.empty();
            }
            Long price = prices.get(skuId);
            if (price == null) {
                return Optional.empty();
            }
            return Optional.of(new SellableOfferSnapshot(productId, skuId, price,
                    product.entitlementPlanRef(), product.entitlementKind()));
        }
    }

    static final class InMemoryPrices implements PriceRepository {
        private final Map<Long, Long> priceBySku = new HashMap<>();
        private final Map<Long, Long> versionBySku = new HashMap<>();

        @Override
        public long currentVersion(long skuId) {
            return versionBySku.getOrDefault(skuId, 0L);
        }

        @Override
        public long publish(long skuId, long priceCents, long expectedVersion) {
            long current = currentVersion(skuId);
            if (current != expectedVersion) {
                throw new com.frostloom.market.merchant.OptimisticLockException(
                        "sku " + skuId + " is at version " + current + ", publisher saw " + expectedVersion);
            }
            priceBySku.put(skuId, priceCents);
            versionBySku.put(skuId, current + 1);
            return current + 1;
        }

        @Override
        public Optional<Long> priceOf(long skuId) {
            return Optional.ofNullable(priceBySku.get(skuId));
        }
    }
}
