package com.frostloom.market.edge.messaging;

import com.frostloom.market.messaging.ShopContactDirectory;
import java.util.List;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * The shop's members, as the messaging directory.
 *
 * <p>A buyer/merchant conversation is only readable and answerable by the
 * shop's staff, so the directory is the membership table — the same authority
 * every shop-level right is read from. It is read again when a draft is opened,
 * never cached: a member removed since the draft must not be admitted.
 *
 * <p>Only staff may be contacted through a conversation; the owner is staff
 * too. A suspended shop is still listed here, because membership is the fact
 * and the shop's status is enforced where the shop itself is used.
 */
public final class JdbcShopContactDirectory implements ShopContactDirectory {

    private final JdbcTemplate jdbc;

    public JdbcShopContactDirectory(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public List<String> contactableSubjects(long shopId) {
        return jdbc.query(
                "SELECT subject_id FROM shop_membership WHERE shop_id = ? ORDER BY subject_id",
                (rs, rowNum) -> rs.getString("subject_id"), shopId);
    }
}
