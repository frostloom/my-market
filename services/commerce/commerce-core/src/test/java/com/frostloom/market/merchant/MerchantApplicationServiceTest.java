package com.frostloom.market.merchant;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.ShopMembership;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import org.junit.jupiter.api.Test;

/**
 * The merchant and shop lifecycle, against in-memory repositories.
 *
 * <p>Each case names the production change that would make it fail. A test that
 * would still pass after the guard is removed is not a test of the guard.
 */
class MerchantApplicationServiceTest {

    private final InMemoryApplications applications = new InMemoryApplications();
    private final InMemoryMemberships memberships = new InMemoryMemberships();
    private final MerchantApplicationService service = new MerchantApplicationService(applications, memberships);
    private final ShopMembershipService shopAccess = new ShopMembershipService(memberships);

    private static final MerchantApplyCommand APPLY =
            new MerchantApplyCommand("林记百货", "13800000000");
    private static final Actor OPERATOR = new Actor("operator-1", true);
    private static final Actor CUSTOMER = new Actor("subject-1", false);

    /**
     * Fails if the service lets one subject open a second application while the
     * first is still pending — the duplicate would later become two merchants.
     */
    @Test
    void rejectsDuplicateApplicationForSameSubject() {
        service.apply("subject-1", APPLY);

        assertThrows(IllegalStateException.class, () -> service.apply("subject-1", APPLY));
        assertEquals(1, applications.countApplicationsFor("subject-1"),
                "a rejected duplicate must not be persisted");
    }

    /**
     * Fails if approval ignores the version the reviewer saw. Two operators
     * reviewing the same application from a stale screen must not both win.
     */
    @Test
    void approveRejectsStaleExpectedVersion() {
        long id = service.apply("subject-1", APPLY);

        ApprovedMerchant approved = service.approve(id, OPERATOR, 1L);
        assertEquals(1, approved.merchantId());
        assertTrue(approved.shopId() > 0, "approval must mint the shop the merchant sells in");

        assertThrows(OptimisticLockException.class, () -> service.approve(id, OPERATOR, 1L),
                "a second approval at the old version must not mint a second merchant");
    }

    /**
     * Fails if the operator check is dropped: a plain customer must not be able
     * to approve their own application.
     */
    @Test
    void nonPlatformOperatorCannotApprove() {
        long id = service.apply("subject-1", APPLY);

        assertThrows(ForbiddenException.class, () -> service.approve(id, CUSTOMER, 1L));
        assertEquals(0, applications.countApproved(), "a refused approval changes no state");
    }

    /**
     * Fails if shop roles are modelled as a single platform role. A subject may
     * own one shop and staff another; each authorization is per shop.
     */
    @Test
    void oneSubjectCanHoldRolesInMultipleShops() {
        memberships.add(new ShopMembership("subject-1", 10L, "OWNER"));
        memberships.add(new ShopMembership("subject-1", 20L, "STAFF"));

        assertTrue(shopAccess.authorize("subject-1", 10L, ShopPermission.MANAGE_SHOP).allowed());
        assertTrue(shopAccess.authorize("subject-1", 20L, ShopPermission.MANAGE_PRODUCTS).allowed());
        assertFalse(shopAccess.authorize("subject-1", 20L, ShopPermission.MANAGE_SHOP).allowed(),
                "STAFF must not inherit the owner's shop-management permission");
    }

    /**
     * Fails if a membership is cached or copied into the token: removal has to
     * take effect on the next authorization, not when a token expires.
     */
    @Test
    void revokedMembershipIsRejectedImmediately() {
        memberships.add(new ShopMembership("subject-1", 10L, "OWNER"));
        assertTrue(shopAccess.authorize("subject-1", 10L, ShopPermission.MANAGE_SHOP).allowed());

        memberships.remove("subject-1", 10L);

        assertFalse(shopAccess.authorize("subject-1", 10L, ShopPermission.MANAGE_SHOP).allowed());
    }

    /**
     * Fails if a subject id is ever accepted from the command. The whole point
     * of resolving the buyer from the verified token is that the request body
     * cannot name a different subject; a field here would reopen that door.
     */
    @Test
    void commandCarriesNoSubjectField() {
        List<String> components = new ArrayList<>();
        for (var component : MerchantApplyCommand.class.getRecordComponents()) {
            components.add(component.getName().toLowerCase());
        }
        assertTrue(components.stream().noneMatch(name -> name.contains("subject")),
                "MerchantApplyCommand must not carry a subject: " + components);
    }

    /**
     * Approval must make the applicant the owner of the shop it mints.
     *
     * <p>The console's next step after approval is to draft a product in that
     * shop, and product drafting is gated on {@code shop_membership}. Approval
     * that returned a shop id without a membership would hand the applicant a
     * shop they cannot use — the vertical stops with a 403 on the very next
     * button. The membership is written as part of the same approval, so a
     * crash between the two cannot leave an approved merchant with no shop.
     */
    @Test
    void approvalMakesTheApplicantTheOwnerOfTheMintedShop() {
        long id = service.apply("subject-1", APPLY);

        ApprovedMerchant approved = service.approve(id, OPERATOR, 1L);

        assertTrue(shopAccess.authorize("subject-1", approved.shopId(), ShopPermission.MANAGE_SHOP).allowed(),
                "the approved applicant must own the shop the approval minted");
        assertFalse(shopAccess.authorize("someone-else", approved.shopId(), ShopPermission.MANAGE_SHOP).allowed(),
                "approval must not grant anyone else a role in the new shop");
    }

    // ---- in-memory repositories: real behaviour, no mocking framework ----

    static final class InMemoryApplications implements MerchantApplicationRepository {
        private final Map<Long, MerchantApplication> byId = new HashMap<>();
        private long nextId = 1;

        @Override
        public Optional<MerchantApplication> findPendingForSubject(String subjectId) {
            return byId.values().stream()
                    .filter(a -> a.subjectId().equals(subjectId))
                    .filter(a -> a.status() == ApplicationStatus.PENDING)
                    .findFirst();
        }

        @Override
        public Optional<MerchantApplication> findById(long id) {
            return Optional.ofNullable(byId.get(id));
        }

        @Override
        public MerchantApplication save(MerchantApplication application) {
            MerchantApplication stored = application.id() == 0
                    ? new MerchantApplication(nextId++, application.subjectId(), application.shopName(),
                            application.contactPhone(), application.status(), application.version())
                    : application;
            byId.put(stored.id(), stored);
            return stored;
        }

        @Override
        public int countApplicationsFor(String subjectId) {
            return (int) byId.values().stream().filter(a -> a.subjectId().equals(subjectId)).count();
        }

        @Override
        public int countApproved() {
            return (int) byId.values().stream().filter(a -> a.status() == ApplicationStatus.APPROVED).count();
        }
    }

    static final class InMemoryMemberships implements ShopMembershipRepository {
        private final List<ShopMembership> rows = new ArrayList<>();

        @Override
        public Optional<ShopMembership> find(String subjectId, long shopId) {
            return rows.stream()
                    .filter(m -> m.subjectId().equals(subjectId) && m.shopId() == shopId)
                    .findFirst();
        }

        @Override
        public void grant(ShopMembership membership) {
            rows.removeIf(m -> m.subjectId().equals(membership.subjectId())
                    && m.shopId() == membership.shopId());
            rows.add(membership);
        }

        void add(ShopMembership membership) {
            rows.add(membership);
        }

        void remove(String subjectId, long shopId) {
            rows.removeIf(m -> m.subjectId().equals(subjectId) && m.shopId() == shopId);
        }
    }
}
