package com.frostloom.market.merchant;

import com.frostloom.market.account.ShopMembership;
import java.util.Map;
import java.util.Optional;
import java.util.Set;

/**
 * Resolves shop permissions from the membership relationship, per request.
 *
 * <p>Nothing here reads a token: the caller has already resolved the subject
 * from the verified principal, and the membership is the only authority for
 * shop-level rights. That is what makes revoking a member take effect on the
 * next call rather than at token expiry.
 *
 * <p>Permissions are per shop and per role. A subject who owns shop 10 and
 * staffs shop 20 holds owner rights in the first and staff rights in the
 * second; neither role leaks into the other shop.
 */
public final class ShopMembershipService {

    private static final Map<String, Set<ShopPermission>> ROLE_PERMISSIONS = Map.of(
            "OWNER", Set.of(ShopPermission.values()),
            "STAFF", Set.of(ShopPermission.MANAGE_PRODUCTS, ShopPermission.VIEW_ORDERS));

    private final ShopMembershipRepository memberships;

    public ShopMembershipService(ShopMembershipRepository memberships) {
        this.memberships = memberships;
    }

    public Decision authorize(String subjectId, long shopId, ShopPermission permission) {
        Optional<ShopMembership> membership = memberships.find(subjectId, shopId);
        if (membership.isEmpty()) {
            return Decision.deny("not a member of shop " + shopId);
        }
        Set<ShopPermission> granted = ROLE_PERMISSIONS.getOrDefault(membership.get().role(), Set.of());
        return granted.contains(permission)
                ? Decision.allow()
                : Decision.deny("role " + membership.get().role() + " lacks " + permission);
    }
}
