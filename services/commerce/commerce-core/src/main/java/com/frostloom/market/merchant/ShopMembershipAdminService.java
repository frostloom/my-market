package com.frostloom.market.merchant;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.governance.AuditTrail;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.Objects;

/**
 * The owner's membership commands.
 *
 * <p>Approval mints the first OWNER. This service manages the people who work
 * in that shop afterwards: an OWNER may add or remove STAFF, while STAFF can
 * neither edit the roster nor grant themselves more access.
 */
public final class ShopMembershipAdminService {

    private static final String OWNER = "OWNER";
    private static final String STAFF = "STAFF";

    private final ShopMembershipService authority;
    private final ShopMembershipRepository memberships;
    private final AuditTrail audit;

    public ShopMembershipAdminService(ShopMembershipService authority,
            ShopMembershipRepository memberships, AuditTrail audit) {
        this.authority = Objects.requireNonNull(authority, "authority");
        this.memberships = Objects.requireNonNull(memberships, "memberships");
        this.audit = Objects.requireNonNull(audit, "audit");
    }

    public List<ShopMembership> members(String actorSubjectId, long shopId) {
        requireOwner(actorSubjectId, shopId);
        return memberships.forShop(shopId);
    }

    public ShopMembership grant(String actorSubjectId, long shopId, String subjectId, String role) {
        requireOwner(actorSubjectId, shopId);
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
        if (!STAFF.equals(role)) {
            throw new IllegalArgumentException("owners may grant only STAFF, not " + role);
        }

        ShopMembership membership = new ShopMembership(subjectId, shopId, role);
        if (!memberships.grant(membership)) {
            throw new IllegalStateException("shop member already exists: " + subjectId);
        }
        audit.record(new AuditTrail.Entry(actorSubjectId, "shop", shopId, "shop.member.grant",
                "granted " + subjectId + " role " + role));
        return membership;
    }

    public void revoke(String actorSubjectId, long shopId, String subjectId) {
        requireOwner(actorSubjectId, shopId);
        ShopMembership target = memberships.find(subjectId, shopId)
                .orElseThrow(() -> new NoSuchElementException("shop member not found: " + subjectId));

        if (OWNER.equals(target.role()) && countOwners(shopId) == 1) {
            throw new IllegalStateException("the last shop owner cannot be removed");
        }
        if (!memberships.revoke(subjectId, shopId)) {
            throw new NoSuchElementException("shop member not found: " + subjectId);
        }
        audit.record(new AuditTrail.Entry(actorSubjectId, "shop", shopId, "shop.member.revoke",
                "removed " + subjectId + " role " + target.role()));
    }

    private void requireOwner(String subjectId, long shopId) {
        Decision decision = authority.authorize(subjectId, shopId, ShopPermission.MANAGE_SHOP);
        if (!decision.allowed()) {
            throw new ForbiddenException(decision.reason());
        }
    }

    private long countOwners(long shopId) {
        return memberships.forShop(shopId).stream().filter(member -> OWNER.equals(member.role())).count();
    }
}
