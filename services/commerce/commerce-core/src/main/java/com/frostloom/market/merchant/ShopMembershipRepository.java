package com.frostloom.market.merchant;

import com.frostloom.market.account.ShopMembership;
import java.util.Optional;

/** Persistence port for shop memberships. */
public interface ShopMembershipRepository {

    Optional<ShopMembership> find(String subjectId, long shopId);

    /**
     * Grants a subject a role in a shop.
     *
     * <p>Idempotent on (subject, shop): a replayed grant sets the same role
     * rather than failing on the primary key, so an approval that is retried
     * after an ambiguous commit does not turn into a duplicate-key error.
     *
     * <p>Defaulted rather than abstract so the read-only implementors — trade's
     * cross-authority reader and the tests' membership fakes — stay lambdas.
     * A store that cannot grant says so loudly instead of silently dropping the
     * write, which is the failure mode that would leave an approved applicant
     * unable to use the shop they were just given.
     */
    default void grant(ShopMembership membership) {
        throw new UnsupportedOperationException(
                "this membership store is read-only and cannot grant a role");
    }
}
