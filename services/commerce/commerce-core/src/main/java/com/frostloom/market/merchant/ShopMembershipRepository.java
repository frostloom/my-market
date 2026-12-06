package com.frostloom.market.merchant;

import com.frostloom.market.account.ShopMembership;
import java.util.Optional;

/** Persistence port for shop memberships. */
public interface ShopMembershipRepository {

    Optional<ShopMembership> find(String subjectId, long shopId);
}
