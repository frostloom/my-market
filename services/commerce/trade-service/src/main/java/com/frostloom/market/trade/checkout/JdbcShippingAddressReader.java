package com.frostloom.market.trade.checkout;

import com.frostloom.market.trade.order.ShippingAddress;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/** Reads customer_address rows through Trade's read-only grant. */
public final class JdbcShippingAddressReader implements ShippingAddressReader {

    private final JdbcTemplate jdbc;

    public JdbcShippingAddressReader(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public Optional<ShippingAddress> find(String subjectId, long addressId) {
        if (subjectId == null || subjectId.isBlank() || addressId <= 0) {
            return Optional.empty();
        }
        return jdbc.query(
                "SELECT id, recipient, phone, province, city, district, detail, label"
                        + " FROM customer_address WHERE id = ? AND subject_id = ?",
                (rs, rowNum) -> new ShippingAddress(rs.getLong("id"),
                        rs.getString("recipient"), rs.getString("phone"),
                        rs.getString("province"), rs.getString("city"),
                        rs.getString("district"), rs.getString("detail"),
                        rs.getString("label")),
                addressId, subjectId).stream().findFirst();
    }
}
