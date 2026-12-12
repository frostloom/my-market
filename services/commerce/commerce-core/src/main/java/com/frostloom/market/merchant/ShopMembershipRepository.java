package com.frostloom.market.merchant;

import com.frostloom.market.account.ShopMembership;
import java.util.List;
import java.util.Optional;

/** Persistence port for shop memberships. */
public interface ShopMembershipRepository {

    Optional<ShopMembership> find(String subjectId, long shopId);

    /**
     * Every shop the subject belongs to.
     *
     * <p>A merchant's console opens by asking "which shops are mine?" — without
     * this read the page has to be told a shop id out of band, which is not a
     * merchant console. Ordered by shop id so the list is stable between reads.
     *
     * <p>Defaulted to empty so a test double that only answers {@link #find}
     * still compiles; the JDBC adapter overrides it.
     */
    default List<ShopMembership> forSubject(String subjectId) {
        return List.of();
    }

    /**
     * Every member of one shop, ordered by subject.
     *
     * <p>The owner's roster. Unlike {@link #forSubject} this is an
     * administrative read: the caller has already been authorized for
     * {@link ShopPermission#MANAGE_SHOP}, and the answer names other people.
     * It is deliberately not part of what a merchant console's shop list reads.
     *
     * <p>Defaulted to empty for the same reason as {@link #forSubject}: a double
     * that only answers {@link #find} stays valid.
     */
    default List<ShopMembership> forShop(long shopId) {
        return List.of();
    }

    /**
     * Adds one membership row.
     *
     * <p>The table's primary key is {@code (subject_id, shop_id)}, so a second
     * grant for the same pair matches nothing. That is the concurrency story:
     * two owners adding one person at once produce one row, and the loser is
     * told the member already exists rather than silently changing their role.
     *
     * @return whether the row was inserted (false: the member already exists)
     */
    default boolean grant(ShopMembership membership) {
        throw new UnsupportedOperationException(
                "this repository cannot grant memberships: writes belong to the edge's commerce account");
    }

    /**
     * Removes one membership row.
     *
     * <p>Plain delete, not a soft delete: the membership is an authority fact
     * read on every request, and a revoked row that still exists would have to
     * be filtered by every reader. The audit trail is the record that a member
     * was once here — the row is not.
     *
     * @return whether a row was removed
     */
    default boolean revoke(String subjectId, long shopId) {
        throw new UnsupportedOperationException(
                "this repository cannot revoke memberships: writes belong to the edge's commerce account");
    }
}
