package com.frostloom.market.account;

import java.util.List;
import java.util.Optional;

/** Persistent customer profile, address book and favorite products. */
public interface CustomerAccountRepository {

    Optional<Profile> profile(String subjectId);

    Profile saveProfile(String subjectId, ProfileCommand command, long expectedVersion);

    List<Address> addresses(String subjectId);

    Address createAddress(String subjectId, AddressCommand command, boolean makeDefault);

    Address updateAddress(String subjectId, long addressId, AddressCommand command,
            boolean makeDefault, long expectedVersion);

    void deleteAddress(String subjectId, long addressId);

    List<Long> favoriteProductIds(String subjectId);

    boolean addFavorite(String subjectId, long productId);

    boolean removeFavorite(String subjectId, long productId);

    record Profile(String subjectId, String email, String displayName, String phone,
            String avatarUrl, long version) {
    }

    record Address(long id, String subjectId, String recipient, String phone, String province,
            String city, String district, String detail, String label, boolean isDefault,
            long version) {
    }

    record ProfileCommand(String email, String displayName, String phone, String avatarUrl) {
    }

    record AddressCommand(String recipient, String phone, String province, String city,
            String district, String detail, String label) {
    }
}
