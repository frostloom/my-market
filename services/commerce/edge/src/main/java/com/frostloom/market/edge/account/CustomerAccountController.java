package com.frostloom.market.edge.account;

import com.frostloom.market.account.CustomerAccountRepository;
import com.frostloom.market.account.CustomerAccountRepository.Address;
import com.frostloom.market.account.CustomerAccountRepository.AddressCommand;
import com.frostloom.market.account.CustomerAccountRepository.Profile;
import com.frostloom.market.account.CustomerAccountRepository.ProfileCommand;
import com.frostloom.market.catalog.CatalogRepository;
import com.frostloom.market.catalog.ProductStatus;
import com.frostloom.market.security.PrincipalContext;
import java.util.List;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.PutMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The signed-in customer's own profile, address book and favorites.
 *
 * <p>Every route derives the owner from the verified principal. Any
 * {@code subjectId} sent in a body is accepted and ignored so one account
 * cannot edit another's details by naming them.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/me")
public class CustomerAccountController {

    private final CustomerAccountRepository accounts;
    private final CatalogRepository catalog;

    public CustomerAccountController(CustomerAccountRepository accounts, CatalogRepository catalog) {
        this.accounts = accounts;
        this.catalog = catalog;
    }

    @GetMapping("/profile")
    public ResponseEntity<ProfileView> profile(PrincipalContext principal) {
        ProfileView view = accounts.profile(principal.subjectId())
                .map(ProfileView::of)
                .orElseGet(() -> new ProfileView(principal.subjectId(), "", "", "", "", 0L));
        return ResponseEntity.ok(view);
    }

    @PutMapping("/profile")
    public ResponseEntity<ProfileView> saveProfile(PrincipalContext principal,
            @RequestBody ProfileRequest request) {
        long expectedVersion = request.expectedVersion() == null ? 0L : request.expectedVersion();
        Profile saved = accounts.saveProfile(principal.subjectId(),
                new ProfileCommand(request.email(), request.displayName(), request.phone(),
                        request.avatarUrl()), expectedVersion);
        return ResponseEntity.ok(ProfileView.of(saved));
    }

    @GetMapping("/addresses")
    public ResponseEntity<List<AddressView>> addresses(PrincipalContext principal) {
        return ResponseEntity.ok(accounts.addresses(principal.subjectId()).stream()
                .map(AddressView::of).toList());
    }

    @PostMapping("/addresses")
    public ResponseEntity<AddressView> createAddress(PrincipalContext principal,
            @RequestBody AddressRequest request) {
        Address created = accounts.createAddress(principal.subjectId(), command(request),
                Boolean.TRUE.equals(request.isDefault()));
        return ResponseEntity.status(HttpStatus.CREATED).body(AddressView.of(created));
    }

    @PutMapping("/addresses/{addressId}")
    public ResponseEntity<AddressView> updateAddress(PrincipalContext principal,
            @PathVariable long addressId, @RequestBody AddressRequest request) {
        long expectedVersion = request.expectedVersion() == null ? 0L : request.expectedVersion();
        Address updated = accounts.updateAddress(principal.subjectId(), addressId,
                command(request), Boolean.TRUE.equals(request.isDefault()), expectedVersion);
        return ResponseEntity.ok(AddressView.of(updated));
    }

    @DeleteMapping("/addresses/{addressId}")
    public ResponseEntity<Void> deleteAddress(PrincipalContext principal,
            @PathVariable long addressId) {
        accounts.deleteAddress(principal.subjectId(), addressId);
        return ResponseEntity.noContent().build();
    }

    @GetMapping("/favorites")
    public ResponseEntity<List<Long>> favorites(PrincipalContext principal) {
        return ResponseEntity.ok(accounts.favoriteProductIds(principal.subjectId()));
    }

    @PostMapping("/favorites/{productId}")
    public ResponseEntity<Void> addFavorite(PrincipalContext principal, @PathVariable long productId) {
        var product = catalog.findById(productId)
                .filter(found -> found.status() == ProductStatus.PUBLISHED)
                .orElseThrow(() -> new NoSuchElementException("unknown published product " + productId));
        accounts.addFavorite(principal.subjectId(), product.id());
        return ResponseEntity.status(HttpStatus.CREATED).build();
    }

    @DeleteMapping("/favorites/{productId}")
    public ResponseEntity<Void> removeFavorite(PrincipalContext principal,
            @PathVariable long productId) {
        accounts.removeFavorite(principal.subjectId(), productId);
        return ResponseEntity.noContent().build();
    }

    private static AddressCommand command(AddressRequest request) {
        return new AddressCommand(request.recipient(), request.phone(), request.province(),
                request.city(), request.district(), request.detail(), request.label());
    }

    public record ProfileRequest(String email, String displayName, String phone, String avatarUrl,
            Long expectedVersion, String subjectId) {
    }

    public record ProfileView(String subjectId, String email, String displayName, String phone,
            String avatarUrl, long version) {
        static ProfileView of(Profile profile) {
            return new ProfileView(profile.subjectId(), profile.email(), profile.displayName(),
                    profile.phone(), profile.avatarUrl(), profile.version());
        }
    }

    public record AddressRequest(String recipient, String phone, String province, String city,
            String district, String detail, String label, Boolean isDefault, Long expectedVersion,
            String subjectId) {
    }

    public record AddressView(long addressId, String recipient, String phone, String province,
            String city, String district, String detail, String label, boolean isDefault,
            long version) {
        static AddressView of(Address address) {
            return new AddressView(address.id(), address.recipient(), address.phone(),
                    address.province(), address.city(), address.district(), address.detail(),
                    address.label(), address.isDefault(), address.version());
        }
    }
}
