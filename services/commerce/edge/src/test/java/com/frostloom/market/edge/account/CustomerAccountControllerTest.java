package com.frostloom.market.edge.account;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.CustomerAccountRepository;
import com.frostloom.market.catalog.CatalogRepository;
import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.Product;
import com.frostloom.market.catalog.ProductStatus;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.merchant.OptimisticLockException;
import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Optional;
import java.util.Set;
import org.junit.jupiter.api.Test;

class CustomerAccountControllerTest {

    private final InMemoryAccounts accounts = new InMemoryAccounts();
    private final InMemoryCatalog catalog = new InMemoryCatalog();
    private final CustomerAccountController controller =
            new CustomerAccountController(accounts, catalog);

    private static PrincipalContext principal(String subject, String... roles) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of(roles), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    @Test
    void profileStartsEmptyAndUsesOptimisticVersions() {
        var initial = controller.profile(principal("buyer-1", "customer")).getBody();
        assertEquals(0L, initial.version());
        assertEquals("buyer-1", initial.subjectId());

        var saved = controller.saveProfile(principal("buyer-1", "customer"),
                new CustomerAccountController.ProfileRequest("a@example.test", "小林", "13800000000",
                        "", 0L, "forged")).getBody();
        assertEquals(1L, saved.version());
        assertEquals("小林", saved.displayName());

        assertThrows(OptimisticLockException.class, () -> controller.saveProfile(
                principal("buyer-1", "customer"),
                new CustomerAccountController.ProfileRequest("b@example.test", "改名", "", "", 0L, null)));
        assertEquals("小林", accounts.profile("buyer-1").orElseThrow().displayName());
    }

    @Test
    void addressesStayScopedToTheVerifiedSubjectAndKeepOneDefault() {
        var first = controller.createAddress(principal("buyer-1", "customer"),
                new CustomerAccountController.AddressRequest("小林", "13800000000", "浙江", "杭州",
                        "西湖", "文三路 1 号", "家", false, null, "forged")).getBody();
        assertTrue(first.isDefault(), "the first address becomes the default");
        var second = controller.createAddress(principal("buyer-1", "customer"),
                new CustomerAccountController.AddressRequest("小王", "13900000000", "上海", "上海",
                        "浦东", "世纪大道 2 号", "公司", true, null, null)).getBody();
        List<CustomerAccountController.AddressView> listed =
                controller.addresses(principal("buyer-1", "customer")).getBody();
        assertEquals(2, listed.size());
        assertTrue(listed.stream().filter(CustomerAccountController.AddressView::isDefault)
                .anyMatch(address -> address.addressId() == second.addressId()));
        assertFalse(listed.stream().filter(CustomerAccountController.AddressView::isDefault)
                .anyMatch(address -> address.addressId() == first.addressId()));

        assertThrows(NoSuchElementException.class, () -> controller.updateAddress(
                principal("buyer-2", "customer"), first.addressId(),
                new CustomerAccountController.AddressRequest("x", "1", "x", "x", "", "x", "",
                        false, 1L, null)));
        assertThrows(NoSuchElementException.class, () -> controller.deleteAddress(
                principal("buyer-2", "customer"), first.addressId()));

        var updated = controller.updateAddress(principal("buyer-1", "customer"), first.addressId(),
                new CustomerAccountController.AddressRequest("小林", "13800000000", "浙江", "杭州",
                        "西湖", "文三路 99 号", "家", false, 1L, null)).getBody();
        assertEquals(2L, updated.version());
        assertEquals("文三路 99 号", updated.detail());

        controller.deleteAddress(principal("buyer-1", "customer"), first.addressId());
        assertEquals(1, controller.addresses(principal("buyer-1", "customer")).getBody().size());
    }

    @Test
    void favoritesOnlyAcceptPublishedProducts() {
        catalog.put(new Product(10L, 7L, "保温杯", "", false, null, EntitlementKind.NONE,
                ProductStatus.PUBLISHED, 1L));
        catalog.put(new Product(11L, 7L, "草稿", "", false, null, EntitlementKind.NONE,
                ProductStatus.DRAFT, 1L));

        assertThrows(NoSuchElementException.class, () -> controller.addFavorite(
                principal("buyer-1", "customer"), 11L));
        controller.addFavorite(principal("buyer-1", "customer"), 10L);
        assertEquals(List.of(10L), controller.favorites(principal("buyer-1", "customer")).getBody());
        assertEquals(List.of(), controller.favorites(principal("buyer-2", "customer")).getBody());

        controller.removeFavorite(principal("buyer-1", "customer"), 10L);
        assertEquals(List.of(), controller.favorites(principal("buyer-1", "customer")).getBody());
    }

    static final class InMemoryAccounts implements CustomerAccountRepository {
        private final Map<String, Profile> profiles = new HashMap<>();
        private final Map<Long, Address> addresses = new HashMap<>();
        private final Map<String, Set<Long>> favorites = new HashMap<>();
        private long nextAddressId = 1;

        @Override
        public Optional<Profile> profile(String subjectId) {
            return Optional.ofNullable(profiles.get(subjectId));
        }

        @Override
        public Profile saveProfile(String subjectId, ProfileCommand command, long expectedVersion) {
            Profile existing = profiles.get(subjectId);
            long current = existing == null ? 0L : existing.version();
            if (current != expectedVersion) {
                throw new OptimisticLockException("stale profile");
            }
            Profile saved = new Profile(subjectId, command.email(), command.displayName(),
                    command.phone(), command.avatarUrl(), current + 1);
            profiles.put(subjectId, saved);
            return saved;
        }

        @Override
        public List<Address> addresses(String subjectId) {
            return addresses.values().stream()
                    .filter(address -> address.subjectId().equals(subjectId))
                    .sorted(Comparator.comparing(Address::isDefault).reversed()
                            .thenComparing(Comparator.comparingLong(Address::id).reversed()))
                    .toList();
        }

        @Override
        public Address createAddress(String subjectId, AddressCommand command, boolean makeDefault) {
            List<Address> existing = addresses(subjectId);
            boolean isDefault = makeDefault || existing.isEmpty();
            if (isDefault) {
                for (Address address : existing) {
                    if (address.isDefault()) {
                        addresses.put(address.id(), withDefault(address, false));
                    }
                }
            }
            Address created = new Address(nextAddressId++, subjectId, command.recipient(),
                    command.phone(), command.province(), command.city(), command.district(),
                    command.detail(), command.label(), isDefault, 1L);
            addresses.put(created.id(), created);
            return created;
        }

        @Override
        public Address updateAddress(String subjectId, long addressId, AddressCommand command,
                boolean makeDefault, long expectedVersion) {
            Address existing = addresses.get(addressId);
            if (existing == null || !existing.subjectId().equals(subjectId)) {
                throw new NoSuchElementException("unknown address " + addressId);
            }
            if (existing.version() != expectedVersion) {
                throw new OptimisticLockException("stale address");
            }
            if (makeDefault) {
                for (Address address : addresses(subjectId)) {
                    addresses.put(address.id(), withDefault(address, address.id() == addressId));
                }
            }
            Address updated = new Address(addressId, subjectId, command.recipient(), command.phone(),
                    command.province(), command.city(), command.district(), command.detail(),
                    command.label(), makeDefault, existing.version() + 1);
            addresses.put(addressId, updated);
            return updated;
        }

        @Override
        public void deleteAddress(String subjectId, long addressId) {
            Address existing = addresses.get(addressId);
            if (existing == null || !existing.subjectId().equals(subjectId)) {
                throw new NoSuchElementException("unknown address " + addressId);
            }
            addresses.remove(addressId);
        }

        @Override
        public List<Long> favoriteProductIds(String subjectId) {
            return new ArrayList<>(favorites.getOrDefault(subjectId, Set.of()));
        }

        @Override
        public boolean addFavorite(String subjectId, long productId) {
            return favorites.computeIfAbsent(subjectId, key -> new HashSet<>()).add(productId);
        }

        @Override
        public boolean removeFavorite(String subjectId, long productId) {
            return favorites.getOrDefault(subjectId, Set.of()).remove(productId);
        }

        private static Address withDefault(Address address, boolean isDefault) {
            return new Address(address.id(), address.subjectId(), address.recipient(),
                    address.phone(), address.province(), address.city(), address.district(),
                    address.detail(), address.label(), isDefault, address.version());
        }
    }

    static final class InMemoryCatalog implements CatalogRepository {
        private final Map<Long, Product> products = new HashMap<>();

        void put(Product product) {
            products.put(product.id(), product);
        }

        @Override
        public boolean isMember(String subjectId, long shopId) {
            return false;
        }

        @Override
        public boolean shopExists(long shopId) {
            return products.values().stream().anyMatch(p -> p.shopId() == shopId);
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
