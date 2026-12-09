package com.frostloom.market.edge.merchant;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.merchant.ShopMembershipRepository;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;

/**
 * JDBC persistence for shop memberships.
 *
 * <p>Read per request, never cached and never copied into a token: that is what
 * makes revoking a member take effect on the next call rather than at expiry.
 */
public final class JdbcShopMembershipRepository implements ShopMembershipRepository {

    private final JdbcTemplate jdbc;

    public JdbcShopMembershipRepository(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @Override
    public Optional<ShopMembership> find(String subjectId, long shopId) {
        List<ShopMembership> rows = jdbc.query(
                "SELECT subject_id, shop_id, role FROM shop_membership WHERE subject_id = ? AND shop_id = ?",
                (rs, rowNum) -> new ShopMembership(
                        rs.getString("subject_id"), rs.getLong("shop_id"), rs.getString("role")),
                subjectId, shopId);
        return rows.stream().findFirst();
    }

    @Override
    public void grant(ShopMembership membership) {
        // Idempotent on the primary key: a retried approval must converge, not
        // fail. The role is overwritten so a re-grant can also correct it.
        jdbc.update(
                "INSERT INTO shop_membership (subject_id, shop_id, role) VALUES (?, ?, ?)"
                        + " ON DUPLICATE KEY UPDATE role = VALUES(role)",
                membership.subjectId(), membership.shopId(), membership.role());
    }
}
