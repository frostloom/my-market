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
}
