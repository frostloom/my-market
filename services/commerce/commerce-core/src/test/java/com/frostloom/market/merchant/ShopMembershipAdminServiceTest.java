package com.frostloom.market.merchant;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.governance.InMemoryAuditTrail;
import java.util.ArrayList;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The owner's side of shop membership: who may join, who may be removed.
 *
 * <p>Until now {@code shop_membership} had exactly one production writer — the
 * approval transaction that mints the applicant's OWNER row. Nothing could grant
 * a STAFF member, so the role existed in the permission table and could never be
 * held. This service is that missing write, and every rule here is one the
 * permission model already assumed.
 *
 * <p>Each test names the production change that would make it fail.
 */
class ShopMembershipAdminServiceTest {

    private static final long SHOP = 7L;
    private static final long OTHER_SHOP = 8L;
    private static final String OWNER = "owner-1";
    private static final String SECOND_OWNER = "owner-2";
    private static final String STAFF = "staff-1";
    private static final String STRANGER = "stranger-1";

    private final InMemoryMemberships memberships = new InMemoryMemberships();
    private final InMemoryAuditTrail audit = new InMemoryAuditTrail();
    private final ShopMembershipAdminService service = new ShopMembershipAdminService(
            new ShopMembershipService(memberships), memberships, audit);

    private void ownerOfShop() {
        memberships.add(new ShopMembership(OWNER, SHOP, "OWNER"));
    }

    /**
     * The whole point: an owner adds a member, and the permission the role
     * carries starts working for them.
     */
    @Test
    void anOwnerGrantsStaff() {
        ownerOfShop();

        ShopMembership granted = service.grant(OWNER, SHOP, STAFF, "STAFF");

        assertEquals(STAFF, granted.subjectId());
        assertEquals("STAFF", granted.role());
        assertEquals(List.of(OWNER, STAFF), service.members(OWNER, SHOP).stream()
                .map(ShopMembership::subjectId).sorted().toList(),
                "the granted member is on the roster");
    }

    /**
     * Fails if the grant skips the permission check. Staff editing the roster
     * would let them promote themselves or remove the owner who hired them.
     */
    @Test
    void aStaffMemberCannotGrant() {
        ownerOfShop();
        memberships.add(new ShopMembership(STAFF, SHOP, "STAFF"));

        assertThrows(ForbiddenException.class, () -> service.grant(STAFF, SHOP, STRANGER, "STAFF"));
        assertTrue(memberships.find(STRANGER, SHOP).isEmpty(), "a refused grant writes nothing");
    }

    /** Fails if membership of *some* shop is enough to manage this one. */
    @Test
    void anOwnerOfAnotherShopCannotGrantHere() {
        memberships.add(new ShopMembership(OWNER, OTHER_SHOP, "OWNER"));

        assertThrows(ForbiddenException.class, () -> service.grant(OWNER, SHOP, STRANGER, "STAFF"));
        assertTrue(memberships.find(STRANGER, SHOP).isEmpty());
    }

    /** Fails if a caller with no membership at all reaches the write. */
    @Test
    void aStrangerCannotGrant() {
        ownerOfShop();

        assertThrows(ForbiddenException.class, () -> service.grant(STRANGER, SHOP, STRANGER, "STAFF"));
    }

    /**
     * OWNER is minted by the platform's approval, not by an existing owner.
     *
     * <p>If an owner could grant OWNER, one merchant could hand out shop
     * ownership with no platform review, and the question "who approved this
     * merchant" would have no answer. The role is therefore not grantable here,
     * and the refusal names the one that is.
     */
    @Test
    void theOwnerRoleIsNotGrantable() {
        ownerOfShop();

        IllegalArgumentException refusal = assertThrows(IllegalArgumentException.class,
                () -> service.grant(OWNER, SHOP, STRANGER, "OWNER"));
        assertTrue(refusal.getMessage().contains("STAFF"),
                "the refusal must name the role that is grantable: " + refusal.getMessage());
        assertTrue(memberships.find(STRANGER, SHOP).isEmpty(), "a refused grant writes nothing");
    }

    /** Fails if an unknown role is written to the table: the permission map would read it as nothing. */
    @Test
    void anUnknownRoleIsRefused() {
        ownerOfShop();

        assertThrows(IllegalArgumentException.class, () -> service.grant(OWNER, SHOP, STRANGER, "SUPERUSER"));
        assertTrue(memberships.find(STRANGER, SHOP).isEmpty());
    }

    /** Fails if a blank subject is accepted: the row would name nobody. */
    @Test
    void aBlankSubjectIsRefused() {
        ownerOfShop();

        assertThrows(IllegalArgumentException.class, () -> service.grant(OWNER, SHOP, "  ", "STAFF"));
    }

    /**
     * Fails if a second grant silently overwrites the first. An "add" that
     * changes an existing member's role would be a privilege change with no
     * audit entry and no version — the two facts the audit exists to record.
     */
    @Test
    void grantingAnExistingMemberIsAConflict() {
        ownerOfShop();
        memberships.add(new ShopMembership(STAFF, SHOP, "STAFF"));

        assertThrows(IllegalStateException.class, () -> service.grant(OWNER, SHOP, STAFF, "STAFF"));
        assertEquals("STAFF", memberships.find(STAFF, SHOP).orElseThrow().role());
        assertTrue(audit.actionsFor("shop", SHOP).isEmpty(), "a refused grant is not audited as a change");
    }

    /**
     * The audit names the actor, the target and the role.
     *
     * <p>The authorization matrix requires a membership change to record the
     * roles before and after: without it nobody can answer "who gave this person
     * access, and when".
     */
    @Test
    void theGrantIsAuditedWithItsActorAndTarget() {
        ownerOfShop();

        service.grant(OWNER, SHOP, STAFF, "STAFF");

        var entry = audit.entriesFor("shop", SHOP).get(0);
        assertEquals(OWNER, entry.actorSubjectId());
        assertEquals("shop.member.grant", entry.action());
        assertTrue(entry.detail().contains(STAFF), "the detail names the member: " + entry.detail());
        assertTrue(entry.detail().contains("STAFF"), "the detail names the role: " + entry.detail());
    }

    /** The other half of management: removing a member takes effect on their next request. */
    @Test
    void anOwnerRevokesStaff() {
        ownerOfShop();
        memberships.add(new ShopMembership(STAFF, SHOP, "STAFF"));

        service.revoke(OWNER, SHOP, STAFF);

        assertTrue(memberships.find(STAFF, SHOP).isEmpty());
        assertEquals(List.of("shop.member.revoke"), audit.actionsFor("shop", SHOP));
    }

    /** Fails if a staff member can remove the owner who hired them. */
    @Test
    void aStaffMemberCannotRevoke() {
        ownerOfShop();
        memberships.add(new ShopMembership(STAFF, SHOP, "STAFF"));

        assertThrows(ForbiddenException.class, () -> service.revoke(STAFF, SHOP, OWNER));
        assertTrue(memberships.find(OWNER, SHOP).isPresent());
    }

    /**
     * Fails if the last owner can be removed. A shop with no owner can never
     * have its members managed again — no route could grant the next owner,
     * because every route checks for one.
     */
    @Test
    void theLastOwnerCannotBeRemoved() {
        ownerOfShop();

        assertThrows(IllegalStateException.class, () -> service.revoke(OWNER, SHOP, OWNER));
        assertTrue(memberships.find(OWNER, SHOP).isPresent(), "the refusal changes nothing");
        assertTrue(audit.actionsFor("shop", SHOP).isEmpty(), "a refused revocation is not audited");
    }

    /**
     * The guard is "the last owner", not "any owner". One of two owners may
     * leave; refusing that would trap a co-owner in a shop they sold or left.
     */
    @Test
    void anOwnerMayLeaveWhileAnotherOwnerRemains() {
        ownerOfShop();
        memberships.add(new ShopMembership(SECOND_OWNER, SHOP, "OWNER"));

        service.revoke(OWNER, SHOP, OWNER);

        assertTrue(memberships.find(OWNER, SHOP).isEmpty());
        assertTrue(memberships.find(SECOND_OWNER, SHOP).isPresent());
    }

    /** Fails if removing someone who is not there is reported as a removal. */
    @Test
    void revokingANonMemberIsNotFound() {
        ownerOfShop();

        assertThrows(NoSuchElementException.class, () -> service.revoke(OWNER, SHOP, STRANGER));
        assertTrue(audit.actionsFor("shop", SHOP).isEmpty());
    }

    /**
     * The roster is the owner's administrative view. Staff hold VIEW_ORDERS and
     * MANAGE_PRODUCTS; neither is the right to see who else works here.
     */
    @Test
    void onlyAnOwnerCanReadTheRoster() {
        ownerOfShop();
        memberships.add(new ShopMembership(STAFF, SHOP, "STAFF"));

        assertThrows(ForbiddenException.class, () -> service.members(STAFF, SHOP));
        assertThrows(ForbiddenException.class, () -> service.members(STRANGER, SHOP));
        assertEquals(2, service.members(OWNER, SHOP).size());
    }

    // ---- an in-memory repository: real behaviour, no mocking framework ----

    static final class InMemoryMemberships implements ShopMembershipRepository {
        private final List<ShopMembership> rows = new ArrayList<>();

        void add(ShopMembership membership) {
            rows.add(membership);
        }

        @Override
        public Optional<ShopMembership> find(String subjectId, long shopId) {
            return rows.stream()
                    .filter(m -> m.subjectId().equals(subjectId) && m.shopId() == shopId)
                    .findFirst();
        }

        @Override
        public List<ShopMembership> forSubject(String subjectId) {
            return rows.stream().filter(m -> m.subjectId().equals(subjectId)).toList();
        }

        @Override
        public List<ShopMembership> forShop(long shopId) {
            return rows.stream().filter(m -> m.shopId() == shopId)
                    .sorted(java.util.Comparator.comparing(ShopMembership::subjectId)).toList();
        }

        @Override
        public boolean grant(ShopMembership membership) {
            if (find(membership.subjectId(), membership.shopId()).isPresent()) {
                return false;
            }
            rows.add(membership);
            return true;
        }

        @Override
        public boolean revoke(String subjectId, long shopId) {
            return rows.removeIf(m -> m.subjectId().equals(subjectId) && m.shopId() == shopId);
        }
    }
}
