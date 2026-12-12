package com.frostloom.market.edge.merchant;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.merchant.ShopMembershipRepository;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.dao.DuplicateKeyException;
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

    /**
     * Every shop the subject belongs to.
     *
     * <p>The join reaches {@code shop} for its name and status so the merchant's
     * console opens on a named shop rather than an id. A membership whose shop
     * row is gone is skipped: it is a dangling grant, and offering it would send
     * the merchant to a shop that cannot answer.
     */
    @Override
    public List<ShopMembership> forSubject(String subjectId) {
        return jdbc.query(
                "SELECT m.subject_id, m.shop_id, m.role"
                        + " FROM shop_membership m"
                        + " JOIN shop s ON s.id = m.shop_id"
                        + " WHERE m.subject_id = ? ORDER BY m.shop_id",
                (rs, rowNum) -> new ShopMembership(
                        rs.getString("subject_id"), rs.getLong("shop_id"), rs.getString("role")),
                subjectId);
    }

    @Override
    public List<ShopMembership> forShop(long shopId) {
        return jdbc.query(
                "SELECT subject_id, shop_id, role FROM shop_membership"
                        + " WHERE shop_id = ? ORDER BY subject_id",
                (rs, rowNum) -> new ShopMembership(
                        rs.getString("subject_id"), rs.getLong("shop_id"), rs.getString("role")),
                shopId);
    }

    @Override
    public boolean grant(ShopMembership membership) {
        try {
            return jdbc.update(
                    "INSERT INTO shop_membership (subject_id, shop_id, role) VALUES (?, ?, ?)",
                    membership.subjectId(), membership.shopId(), membership.role()) == 1;
        } catch (DuplicateKeyException duplicate) {
            return false;
        }
    }

    @Override
    public boolean revoke(String subjectId, long shopId) {
        return jdbc.update(
                "DELETE FROM shop_membership WHERE subject_id = ? AND shop_id = ?",
                subjectId, shopId) == 1;
    }
}
