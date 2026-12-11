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
    private final MerchantApplicationService service = new MerchantApplicationService(applications);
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
     * An operator can turn an application down, and that frees the applicant.
     *
     * <p>Without a rejection the only decisions are approve or leave it in the
     * queue. A shop name typed wrong, or someone who applied by mistake, then
     * holds their one pending application forever: {@link #rejectsDuplicateApplicationForSameSubject}
     * is the rule that makes a second one impossible, so the subject can never
     * apply again and no screen offers a way out. The application stays as a
     * record — it is moved to REJECTED, not deleted.
     */
    @Test
    void anOperatorRejectsAPendingApplicationAndTheSubjectMayApplyAgain() {
        long id = service.apply("subject-1", APPLY);

        service.reject(id, OPERATOR, 1L);

        assertEquals(ApplicationStatus.REJECTED, applications.findById(id).orElseThrow().status(),
                "a rejected application is kept, not deleted");
        assertTrue(applications.findPendingForSubject("subject-1").isEmpty(),
                "a rejected application must stop occupying the subject's pending slot");
        // And the freed slot is real: the same subject can open a corrected one.
        assertTrue(service.apply("subject-1", new MerchantApplyCommand("林记百货（改正）", "13800000000")) > 0);
    }

    /**
     * Fails if rejection is open to the applicant. Rejecting is a platform
     * decision, like approval: an applicant who could do it would clear their
     * own pending slot and bypass the review the queue exists for.
     */
    @Test
    void aNonOperatorCannotReject() {
        long id = service.apply("subject-1", APPLY);

        assertThrows(ForbiddenException.class, () -> service.reject(id, CUSTOMER, 1L));
        assertEquals(ApplicationStatus.PENDING, applications.findById(id).orElseThrow().status(),
                "a refused rejection changes no state");
    }

    /**
     * Fails if rejection ignores the version the reviewer read. Two operators
     * on one screen must not have one reject what the other just approved.
     */
    @Test
    void rejectRejectsAStaleExpectedVersion() {
        long id = service.apply("subject-1", APPLY);

        assertThrows(OptimisticLockException.class, () -> service.reject(id, OPERATOR, 7L));
        assertEquals(ApplicationStatus.PENDING, applications.findById(id).orElseThrow().status());
    }

    /**
     * Fails if a decided application can be decided again. Approve-then-reject
     * would leave the merchant and shop the approval minted in place while the
     * application says it was refused.
     */
    @Test
    void anApprovedApplicationCannotBeRejected() {
        long id = service.apply("subject-1", APPLY);
        service.approve(id, OPERATOR, 1L);

        assertThrows(IllegalStateException.class, () -> service.reject(id, OPERATOR, 2L));
        assertEquals(ApplicationStatus.APPROVED, applications.findById(id).orElseThrow().status());
    }

    /**
     * The queue tells the operator who is applying.
     *
     * <p>The operator's decision is about a person, and until now the queue
     * carried only a shop name and a phone number. Two applications can share
     * a shop name, and a phone number does not identify an account: approving
     * from that screen is approving an applicant the operator cannot name.
     */
    @Test
    void theQueueNamesTheApplicant() {
        long id = service.apply("subject-1", APPLY);

        MerchantApplication queued = service.pending(OPERATOR).stream()
                .filter(application -> application.id() == id)
                .findFirst().orElseThrow();

        assertEquals("subject-1", queued.subjectId(),
                "the queue must carry the applicant's subject so the operator knows whom they decide on");
    }

    /**
     * An operator opens an application in a merchant's name.
     *
     * <p>{@link #apply} takes the applicant from the token; on the operations
     * console that token is the operator's, so using it to onboard a merchant
     * opens the operator's own shop. This route names the merchant instead.
     */
    @Test
    void anOperatorOpensAnApplicationInAMerchantsName() {
        long id = service.applyOnBehalf("merchant-9", OPERATOR, APPLY);

        assertEquals("merchant-9", applications.findById(id).orElseThrow().subjectId());
        assertEquals(1, applications.countApplicationsFor("merchant-9"));
        assertEquals(0, applications.countApplicationsFor("operator-1"),
                "the operator's own subject must not gain an application");
    }

    /**
     * Fails if the on-behalf route is open to anyone with a token. A buyer
     * naming another subject would be opening an application in that person's
     * name — the impersonation the self-service route exists to prevent.
     */
    @Test
    void aNonOperatorCannotOpenAnApplicationForSomeoneElse() {
        assertThrows(ForbiddenException.class,
                () -> service.applyOnBehalf("merchant-9", CUSTOMER, APPLY));
        assertEquals(0, applications.countApplicationsFor("merchant-9"),
                "a refused on-behalf application writes nothing");
    }

    /**
     * Opening an application is not approving it.
     *
     * <p>If on-behalf minted the merchant directly, one person could onboard
     * themselves by naming themselves and never appear in the queue — the
     * review the queue exists for would be skipped.
     */
    @Test
    void anOnBehalfApplicationStillWaitsForReview() {
        long id = service.applyOnBehalf("merchant-9", OPERATOR, APPLY);

        assertEquals(ApplicationStatus.PENDING, applications.findById(id).orElseThrow().status());
        assertEquals(0, applications.countApproved());
        assertTrue(service.pending(OPERATOR).stream().anyMatch(a -> a.id() == id),
                "it must be in the queue like any other application");
    }

    /** The pending rule applies to the named subject, not to the operator. */
    @Test
    void onBehalfRespectsTheTargetsExistingPendingApplication() {
        service.applyOnBehalf("merchant-9", OPERATOR, APPLY);

        assertThrows(IllegalStateException.class,
                () -> service.applyOnBehalf("merchant-9", OPERATOR, new MerchantApplyCommand("第二家", "13900000000")));
    }

    /**
     * The applicant can read where their application stands.
     *
     * <p>Without this read the merchant's own console can only say "you have no
     * shops": a pending or rejected application looks identical to one that was
     * never sent, so the applicant re-applies into a 409 or gives up.
     */
    @Test
    void theApplicantReadsTheirOwnApplication() {
        long id = service.apply("subject-1", APPLY);

        MerchantApplication mine = service.latestFor("subject-1").orElseThrow();

        assertEquals(id, mine.id());
        assertEquals(ApplicationStatus.PENDING, mine.status());
    }

    /**
     * The latest row, not the first one. A rejected application is kept as the
     * record, so a subject who corrected and resubmitted has two rows and the
     * screen must show the one that is waiting.
     */
    @Test
    void theApplicantSeesTheirLatestApplicationNotTheOldest() {
        long rejected = service.apply("subject-1", APPLY);
        service.reject(rejected, OPERATOR, 1L);
        long pending = service.apply("subject-1", new MerchantApplyCommand("林记百货（改正）", "13800000000"));

        assertEquals(pending, service.latestFor("subject-1").orElseThrow().id());
    }

    /**
     * Fails if the read ignores the subject. A merchant must not be able to
     * read someone else's application — there is no argument to name one, and
     * the answer for a stranger is empty.
     */
    @Test
    void aStrangerHasNoApplicationToRead() {
        service.apply("subject-1", APPLY);

        assertTrue(service.latestFor("subject-2").isEmpty(),
                "another subject's application must not answer for this one");
    }

    /** Fails if an approved application stops being readable: the status is the answer. */
    @Test
    void anApprovedApplicationIsStillReadable() {
        long id = service.apply("subject-1", APPLY);
        service.approve(id, OPERATOR, 1L);

        assertEquals(ApplicationStatus.APPROVED, service.latestFor("subject-1").orElseThrow().status());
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
        public Optional<MerchantApplication> findLatestForSubject(String subjectId) {
            return byId.values().stream()
                    .filter(a -> a.subjectId().equals(subjectId))
                    .max(java.util.Comparator.comparingLong(MerchantApplication::id));
        }

        @Override
        public Optional<MerchantApplication> findById(long id) {
            return Optional.ofNullable(byId.get(id));
        }

        @Override
        public List<MerchantApplication> findAllPending() {
            return byId.values().stream()
                    .filter(a -> a.status() == ApplicationStatus.PENDING)
                    .sorted(java.util.Comparator.comparingLong(MerchantApplication::id))
                    .toList();
        }

        @Override
        public Optional<ApprovedMerchant> approve(long applicationId, long expectedVersion) {
            MerchantApplication application = byId.get(applicationId);
            if (application == null || application.version() != expectedVersion
                    || application.status() != ApplicationStatus.PENDING) {
                return Optional.empty();
            }
            byId.put(applicationId, new MerchantApplication(application.id(),
                    application.subjectId(), application.shopName(), application.contactPhone(),
                    ApplicationStatus.APPROVED, application.version() + 1));
            return Optional.of(new ApprovedMerchant(applicationId, applicationId));
        }

        @Override
        public boolean reject(long applicationId, long expectedVersion) {
            MerchantApplication application = byId.get(applicationId);
            if (application == null || application.version() != expectedVersion
                    || application.status() != ApplicationStatus.PENDING) {
                return false;
            }
            byId.put(applicationId, new MerchantApplication(application.id(),
                    application.subjectId(), application.shopName(), application.contactPhone(),
                    ApplicationStatus.REJECTED, application.version() + 1));
            return true;
        }

        @Override
        public MerchantApplication save(MerchantApplication application) {            MerchantApplication stored = application.id() == 0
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

        void add(ShopMembership membership) {
            rows.add(membership);
        }

        void remove(String subjectId, long shopId) {
            rows.removeIf(m -> m.subjectId().equals(subjectId) && m.shopId() == shopId);
        }
    }
}
