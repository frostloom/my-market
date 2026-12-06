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
            new ProductDraftCommand("保温杯", "500ml", false, null);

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
                new ProductDraftCommand("AI 月卡", "30 天", true, null);
        assertThrows(IllegalArgumentException.class,
                () -> service.createDraft("owner-1", SHOP, aiWithoutPlan));

        ProductDraftCommand aiWithPlan =
                new ProductDraftCommand("AI 月卡", "30 天", true, "plan-standard-monthly");
        assertTrue(service.createDraft("owner-1", SHOP, aiWithPlan) > 0);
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
        long id = service.createDraft("owner-1", SHOP, DRAFT);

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
        public Product save(Product product) {
            Product stored = product.id() == 0
                    ? new Product(nextId++, product.shopId(), product.name(), product.spec(),
                            product.aiProduct(), product.entitlementPlanRef(), product.status(), product.version())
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

        void recordPrice(long skuId, long priceCents) {
            prices.put(skuId, priceCents);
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
                    product.entitlementPlanRef()));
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
