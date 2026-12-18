package com.frostloom.market.customer;

import com.frostloom.market.account.CustomerAccountRepository;
import com.frostloom.market.account.CustomerAccountRepository.Address;
import com.frostloom.market.account.CustomerAccountRepository.AddressCommand;
import com.frostloom.market.account.CustomerAccountRepository.Profile;
import com.frostloom.market.account.CustomerAccountRepository.ProfileCommand;

import com.frostloom.market.merchant.OptimisticLockException;
import java.sql.PreparedStatement;
import java.sql.Statement;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;
import org.springframework.transaction.support.TransactionTemplate;

/** JDBC persistence for the subject-keyed customer account tables. */
public final class JdbcCustomerAccountRepository implements CustomerAccountRepository {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;

    public JdbcCustomerAccountRepository(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.transaction = new TransactionTemplate(new DataSourceTransactionManager(dataSource));
    }

    @Override
    public Optional<Profile> profile(String subjectId) {
        return jdbc.query(
                "SELECT subject_id, email, display_name, phone, avatar_url, version"
                        + " FROM customer_profile WHERE subject_id = ?",
                (rs, rowNum) -> new Profile(rs.getString("subject_id"), rs.getString("email"),
                        rs.getString("display_name"), rs.getString("phone"),
                        rs.getString("avatar_url"), rs.getLong("version")),
                subjectId).stream().findFirst();
    }

    @Override
    public Profile saveProfile(String subjectId, ProfileCommand command, long expectedVersion) {
        ProfileCommand clean = clean(command);
        return transaction.execute(status -> {
            Optional<Profile> existing = profile(subjectId);
            if (existing.isEmpty()) {
                if (expectedVersion != 0) {
                    throw new OptimisticLockException(
                            "profile for " + subjectId + " does not exist at version " + expectedVersion);
                }
                jdbc.update("INSERT INTO customer_profile"
                                + " (subject_id, email, display_name, phone, avatar_url, version)"
                                + " VALUES (?, ?, ?, ?, ?, 1)",
                        subjectId, clean.email(), clean.displayName(), clean.phone(), clean.avatarUrl());
            } else {
                if (existing.get().version() != expectedVersion) {
                    throw new OptimisticLockException("profile for " + subjectId + " is at version "
                            + existing.get().version() + ", editor saw " + expectedVersion);
                }
                int moved = jdbc.update("UPDATE customer_profile SET email = ?, display_name = ?,"
                                + " phone = ?, avatar_url = ?, version = version + 1"
                                + " WHERE subject_id = ? AND version = ?",
                        clean.email(), clean.displayName(), clean.phone(), clean.avatarUrl(),
                        subjectId, expectedVersion);
                if (moved == 0) {
                    throw new OptimisticLockException("profile for " + subjectId
                            + " changed while saving at version " + expectedVersion);
                }
            }
            return profile(subjectId).orElseThrow();
        });
    }

    @Override
    public List<Address> addresses(String subjectId) {
        return jdbc.query(
                "SELECT id, subject_id, recipient, phone, province, city, district, detail, label,"
                        + " is_default, version FROM customer_address WHERE subject_id = ?"
                        + " ORDER BY is_default DESC, id DESC",
                (rs, rowNum) -> address(rs), subjectId);
    }

    @Override
    public Address createAddress(String subjectId, AddressCommand command, boolean makeDefault) {
        AddressCommand clean = clean(command);
        return transaction.execute(status -> {
            boolean isDefault = makeDefault;
            Integer count = jdbc.queryForObject(
                    "SELECT COUNT(*) FROM customer_address WHERE subject_id = ?",
                    Integer.class, subjectId);
            if (count != null && count == 0) {
                isDefault = true;
            }
            if (isDefault) {
                jdbc.update("UPDATE customer_address SET is_default = FALSE WHERE subject_id = ?",
                        subjectId);
            }
            boolean defaultAddress = isDefault;
            KeyHolder keys = new GeneratedKeyHolder();
            jdbc.update(connection -> {
                PreparedStatement statement = connection.prepareStatement(
                        "INSERT INTO customer_address (subject_id, recipient, phone, province, city,"
                                + " district, detail, label, is_default, version)"
                                + " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1)",
                        Statement.RETURN_GENERATED_KEYS);
                statement.setString(1, subjectId);
                statement.setString(2, clean.recipient());
                statement.setString(3, clean.phone());
                statement.setString(4, clean.province());
                statement.setString(5, clean.city());
                statement.setString(6, clean.district());
                statement.setString(7, clean.detail());
                statement.setString(8, clean.label());
                statement.setBoolean(9, defaultAddress);
                return statement;
            }, keys);
            Number id = keys.getKey();
            if (id == null) {
                throw new IllegalStateException("address insert assigned no id");
            }
            return addressFor(subjectId, id.longValue()).orElseThrow();
        });
    }

    @Override
    public Address updateAddress(String subjectId, long addressId, AddressCommand command,
            boolean makeDefault, long expectedVersion) {
        AddressCommand clean = clean(command);
        return transaction.execute(status -> {
            Address current = addressFor(subjectId, addressId)
                    .orElseThrow(() -> new NoSuchElementException("unknown address " + addressId));
            if (current.version() != expectedVersion) {
                throw new OptimisticLockException("address " + addressId + " is at version "
                        + current.version() + ", editor saw " + expectedVersion);
            }
            if (makeDefault) {
                jdbc.update("UPDATE customer_address SET is_default = FALSE"
                        + " WHERE subject_id = ? AND id <> ?", subjectId, addressId);
            }
            int moved = jdbc.update(
                    "UPDATE customer_address SET recipient = ?, phone = ?, province = ?, city = ?,"
                            + " district = ?, detail = ?, label = ?, is_default = ?,"
                            + " version = version + 1 WHERE id = ? AND subject_id = ? AND version = ?",
                    clean.recipient(), clean.phone(), clean.province(), clean.city(),
                    clean.district(), clean.detail(), clean.label(), makeDefault,
                    addressId, subjectId, expectedVersion);
            if (moved == 0) {
                throw new OptimisticLockException("address " + addressId
                        + " changed while saving at version " + expectedVersion);
            }
            return addressFor(subjectId, addressId).orElseThrow();
        });
    }

    @Override
    public void deleteAddress(String subjectId, long addressId) {
        int removed = jdbc.update("DELETE FROM customer_address WHERE id = ? AND subject_id = ?",
                addressId, subjectId);
        if (removed == 0) {
            throw new NoSuchElementException("unknown address " + addressId);
        }
    }

    @Override
    public List<Long> favoriteProductIds(String subjectId) {
        return jdbc.query(
                "SELECT product_id FROM customer_favorite WHERE subject_id = ?"
                        + " ORDER BY created_at DESC, product_id DESC",
                (rs, rowNum) -> rs.getLong("product_id"), subjectId);
    }

    @Override
    public boolean addFavorite(String subjectId, long productId) {
        try {
            jdbc.update("INSERT INTO customer_favorite (subject_id, product_id) VALUES (?, ?)",
                    subjectId, productId);
            return true;
        } catch (DuplicateKeyException replay) {
            return false;
        }
    }

    @Override
    public boolean removeFavorite(String subjectId, long productId) {
        return jdbc.update("DELETE FROM customer_favorite WHERE subject_id = ? AND product_id = ?",
                subjectId, productId) > 0;
    }

    private Optional<Address> addressFor(String subjectId, long addressId) {
        return jdbc.query(
                "SELECT id, subject_id, recipient, phone, province, city, district, detail, label,"
                        + " is_default, version FROM customer_address"
                        + " WHERE id = ? AND subject_id = ?",
                (rs, rowNum) -> address(rs), addressId, subjectId).stream().findFirst();
    }

    private static Address address(java.sql.ResultSet rs) throws java.sql.SQLException {
        return new Address(rs.getLong("id"), rs.getString("subject_id"),
                rs.getString("recipient"), rs.getString("phone"), rs.getString("province"),
                rs.getString("city"), rs.getString("district"), rs.getString("detail"),
                rs.getString("label"), rs.getBoolean("is_default"), rs.getLong("version"));
    }

    private static ProfileCommand clean(ProfileCommand command) {
        return new ProfileCommand(
                text(command.email(), 255, "email"),
                text(command.displayName(), 128, "displayName"),
                text(command.phone(), 32, "phone"),
                text(command.avatarUrl(), 512, "avatarUrl"));
    }

    private static AddressCommand clean(AddressCommand command) {
        return new AddressCommand(
                required(command.recipient(), 64, "recipient"),
                required(command.phone(), 32, "phone"),
                required(command.province(), 64, "province"),
                required(command.city(), 64, "city"),
                text(command.district(), 64, "district"),
                required(command.detail(), 255, "detail"),
                text(command.label(), 32, "label"));
    }

    private static String text(String value, int max, String name) {
        String clean = value == null ? "" : value.trim();
        if (clean.length() > max) {
            throw new IllegalArgumentException(name + " must be at most " + max + " characters");
        }
        return clean;
    }

    private static String required(String value, int max, String name) {
        String clean = text(value, max, name);
        if (clean.isEmpty()) {
            throw new IllegalArgumentException(name + " is required");
        }
        return clean;
    }
}
