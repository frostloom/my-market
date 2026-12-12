package com.frostloom.market.edge.merchant;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.ShopMembershipAdminService;
import com.frostloom.market.merchant.ShopMembershipRepository;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The actor is the verified principal, never a body field.
 *
 * <p>Each test names the production change that would make it fail.
 */
class ShopMembershipControllerTest {

    private static final long SHOP = 7L;
    private static final String OWNER = "owner-1";
    private static final String STAFF = "staff-1";

    private final InMemoryMemberships memberships = new InMemoryMemberships();
    private final FakeAuditTrail audit = new FakeAuditTrail();
    private final ShopMembershipController controller = new ShopMembershipController(
            new ShopMembershipAdminService(
                    new ShopMembershipService(memberships), memberships, audit));

    @Test
    void anOwnerReadsTheRosterFromTheirVerifiedIdentity() {
        memberships.add(new ShopMembership(OWNER, SHOP, "OWNER"));
        memberships.add(new ShopMembership(STAFF, SHOP, "STAFF"));

        var members = controller.list(principal(OWNER), SHOP).getBody();

        assertEquals(List.of(
                        new ShopMembershipController.MemberView(OWNER, "OWNER"),
                        new ShopMembershipController.MemberView(STAFF, "STAFF")),
                members);
    }

    /**
     * Fails if the controller reads an actor from the body. A caller could then
     * attribute their write to the owner.
     */
    @Test
    void grantUsesTheVerifiedActorAndIgnoresTheBodySubject() {
        memberships.add(new ShopMembership(OWNER, SHOP, "OWNER"));

        controller.grant(principal(OWNER), SHOP,
                new ShopMembershipController.GrantRequest(STAFF, "STAFF", "forged-owner"));

        assertTrue(memberships.find(STAFF, SHOP).isPresent());
        assertEquals(OWNER, audit.entriesFor("shop", SHOP).get(0).actorSubjectId());
    }

    @Test
    void staffCannotAddAMemberThroughTheRoute() {
        memberships.add(new ShopMembership(OWNER, SHOP, "OWNER"));
        memberships.add(new ShopMembership(STAFF, SHOP, "STAFF"));

        assertThrows(ForbiddenException.class,
                () -> controller.grant(principal(STAFF), SHOP,
                        new ShopMembershipController.GrantRequest("stranger-1", "STAFF", OWNER)));
        assertTrue(memberships.find("stranger-1", SHOP).isEmpty());
    }

    @Test
    void revokeUsesTheVerifiedActor() {
        memberships.add(new ShopMembership(OWNER, SHOP, "OWNER"));
        memberships.add(new ShopMembership(STAFF, SHOP, "STAFF"));

        controller.revoke(principal(OWNER), SHOP, STAFF);

        assertTrue(memberships.find(STAFF, SHOP).isEmpty());
        assertEquals(OWNER, audit.entriesFor("shop", SHOP).get(0).actorSubjectId());
    }

    private static PrincipalContext principal(String subjectId) {
        return new PrincipalContext(subjectId, "https://issuer.example/realms/my-market",
                List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private static final class InMemoryMemberships implements ShopMembershipRepository {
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

    private static final class FakeAuditTrail implements AuditTrail {
        private final List<Entry> entries = new ArrayList<>();

        @Override
        public void record(Entry entry) {
            entries.add(entry);
        }

        @Override
        public List<Entry> entriesFor(String objectType, long objectId) {
            return entries.stream()
                    .filter(entry -> entry.objectType().equals(objectType)
                            && entry.objectId() == objectId)
                    .toList();
        }
    }
}
