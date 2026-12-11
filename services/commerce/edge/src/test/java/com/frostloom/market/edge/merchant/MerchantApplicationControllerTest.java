package com.frostloom.market.edge.merchant;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.merchant.MerchantApplicationRepository;
import com.frostloom.market.merchant.MerchantApplication;
import com.frostloom.market.merchant.MerchantApplicationService;
import com.frostloom.market.merchant.MerchantApplyCommand;
import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The onboarding controller takes the applicant from the verified principal.
 *
 * <p>A body-supplied subject must be ignored. If it were read, one account
 * could open a merchant application in another person's name, and the whole
 * point of verifying a token is that the request body is not trusted.
 *
 * <p>The controller is exercised directly rather than through MockMvc: the
 * security filter chain is already covered by EdgeSecurityTest, and binding a
 * principal here keeps this test about the controller's own decision.
 */
class MerchantApplicationControllerTest {

    private final InMemoryApplications applications = new InMemoryApplications();
    private final MerchantApplicationService service = new MerchantApplicationService(applications);
    private final MerchantApplicationController controller =
            new MerchantApplicationController(service);

    private static PrincipalContext principal(String subjectId) {
        return new PrincipalContext(subjectId, "https://issuer.example/realms/my-market",
                List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    private static PrincipalContext operator(String subjectId) {
        return new PrincipalContext(subjectId, "https://issuer.example/realms/my-market",
                List.of("platform-operator"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    @Test
    void appliesForTheVerifiedSubject() {
        long id = controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null)).getBody();

        assertEquals(1, applications.countApplicationsFor("subject-1"));
        assertEquals(id, applications.findPendingForSubject("subject-1").orElseThrow().id());
    }

    /**
     * Fails if the controller ever reads the body's subject. The request type
     * accepts the field so a client that sends one is not rejected for an
     * unknown property, but the controller must not use it.
     */
    @Test
    void ignoresASubjectSuppliedInTheBody() {
        controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", "forged"));

        assertEquals(0, applications.countApplicationsFor("forged"));
        assertEquals(1, applications.countApplicationsFor("subject-1"));
    }

    @Test
    void aSecondApplicationIsAConflict() {
        controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null));

        assertThrows(IllegalStateException.class, () -> controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("另一家店", "13900000000", null)));
    }

    /**
     * Fails if the operator check is dropped from the route. A customer
     * approving their own application is the one thing the role exists to stop.
     */
    @Test
    void onlyAPlatformOperatorCanApprove() {
        long id = controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null))
                .getBody();

        assertThrows(com.frostloom.market.merchant.ForbiddenException.class,
                () -> controller.approve(principal("subject-1"), id,
                        new MerchantApplicationController.ApproveRequest(1L, null)));
        assertEquals(0, applications.countApproved(), "a refused approval changes no state");
    }

    /**
     * Fails if the queue is open to anyone with a token. The queue carries every
     * applicant's shop name and phone number.
     */
    @Test
    void onlyAPlatformOperatorCanListTheQueue() {
        assertThrows(com.frostloom.market.merchant.ForbiddenException.class,
                () -> controller.pending(principal("subject-1")));
    }

    /**
     * Fails if the approval reads the actor from the body. The body accepts
     * {@code subjectId} for older clients; the operator is the token's subject.
     */
    @Test
    void anApprovalIgnoresTheBodySubject() {
        long id = controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null))
                .getBody();

        MerchantApplicationController.ApprovedMerchantView view = controller.approve(
                operator("operator-1"), id,
                new MerchantApplicationController.ApproveRequest(1L, "forged")).getBody();

        assertEquals(id, view.applicationId());
        assertEquals(1, applications.countApproved());
    }

    /**
     * The queue carries the applicant's subject, so the operator knows whom
     * they are deciding on.
     *
     * <p>Without it the screen shows a shop name and a phone number and the
     * decision is about an unnamed account; two applicants can share a shop
     * name, and a phone number does not identify anyone.
     */
    @Test
    void theQueueNamesTheApplicant() {
        long id = controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null))
                .getBody();

        MerchantApplicationController.ApplicationView queued = controller.pending(operator("operator-1"))
                .getBody().stream().filter(application -> application.applicationId() == id)
                .findFirst().orElseThrow();

        assertEquals("subject-1", queued.subjectId());
    }

    /**
     * An operator turns an application down over HTTP, and the applicant can
     * apply again.
     *
     * <p>This is the route that makes rejection reachable from the console:
     * the service rule is covered in commerce-core, and this pins the mapping
     * — a POST that answers 200 and moves the row.
     */
    @Test
    void anOperatorRejectsAndTheApplicantIsFreed() {
        long id = controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null))
                .getBody();

        controller.reject(operator("operator-1"), id,
                new MerchantApplicationController.ApproveRequest(1L, null));

        assertEquals(com.frostloom.market.merchant.ApplicationStatus.REJECTED,
                applications.findById(id).orElseThrow().status());
        // The freed slot is real: the same applicant opens a corrected one.
        controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货（改正）", "13800000000", null));
        assertEquals(2, applications.countApplicationsFor("subject-1"));
    }

    /**
     * Fails if the reject route forgets the operator check. An applicant who
     * could reject would clear their own pending slot and skip the review.
     */
    @Test
    void onlyAPlatformOperatorCanReject() {
        long id = controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null))
                .getBody();

        assertThrows(com.frostloom.market.merchant.ForbiddenException.class,
                () -> controller.reject(principal("subject-1"), id,
                        new MerchantApplicationController.ApproveRequest(1L, null)));
        assertEquals(com.frostloom.market.merchant.ApplicationStatus.PENDING,
                applications.findById(id).orElseThrow().status());
    }

    /**
     * The onboarding entry point: an operator names the merchant.
     *
     * <p>The applicant route takes the subject from the token, so on this
     * console it opens the operator's own shop. This is the route that actually
     * onboards someone else, and it must create the application under the
     * named subject rather than the caller's.
     */
    @Test
    void anOperatorOpensAnApplicationForTheMerchantItNames() {
        controller.applyOnBehalf(operator("operator-1"),
                new MerchantApplicationController.OnBehalfRequest(
                        "merchant-9", "联营店", "13900000000"));

        assertEquals(1, applications.countApplicationsFor("merchant-9"));
        assertEquals(0, applications.countApplicationsFor("operator-1"));
    }

    /**
     * The applicant reads their own application from the verified subject.
     *
     * <p>This is what the merchant console shows while there is no shop yet:
     * without it a pending application is indistinguishable from never having
     * applied, and the merchant re-submits into a 409.
     */
    @Test
    void theApplicantReadsTheirOwnApplication() {
        long id = controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null))
                .getBody();

        MerchantApplicationController.ApplicationView mine =
                controller.mine(principal("subject-1")).getBody();

        assertEquals(id, mine.applicationId());
        assertEquals("PENDING", mine.status());
        assertEquals(1L, mine.version(), "the status page must show the version the reviewer acts on");
    }

    /**
     * Fails if the read takes a subject from anywhere but the token. A
     * body/query subject would let one account read another's application —
     * the phone number on it included.
     */
    @Test
    void theApplicantReadDoesNotAnswerForAnotherSubject() {
        controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null));

        assertEquals(204, controller.mine(principal("subject-2")).getStatusCode().value(),
                "a stranger has no application, and gets no row about someone else's");
    }

    /**
     * Fails if "never applied" is answered as an error. The merchant console
     * needs the absence as a fact — it is the state in which the form is shown.
     */
    @Test
    void aSubjectWithNoApplicationIsAnEmptyAnswer() {
        assertEquals(204, controller.mine(principal("nobody")).getStatusCode().value());
    }

    /**
     * Fails if the on-behalf route forgets the operator check: a buyer naming
     * another subject is the impersonation the token-derived applicant prevents.
     */
    @Test
    void onlyAPlatformOperatorCanOpenAnApplicationForSomeoneElse() {
        assertThrows(com.frostloom.market.merchant.ForbiddenException.class,
                () -> controller.applyOnBehalf(principal("subject-1"),
                        new MerchantApplicationController.OnBehalfRequest(
                                "merchant-9", "联营店", "13900000000")));
        assertEquals(0, applications.countApplicationsFor("merchant-9"));
    }

    /**
     * Fails if the queue shows a stale version. The operator acts at the version
     * they saw; a queue that answered a constant would make every approval stale.
     */
    @Test
    void theQueueCarriesTheVersionTheOperatorMustSend() {
        long id = controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null))
                .getBody();
        controller.approve(operator("operator-1"), id,
                new MerchantApplicationController.ApproveRequest(1L, null));

        controller.apply(principal("subject-2"),
                new MerchantApplicationController.ApplyRequest("二店", "13900000000", null));

        var queue = controller.pending(operator("operator-1")).getBody();
        assertEquals(1, queue.size(), "the approved application is not waiting");
        assertEquals("二店", queue.get(0).shopName());
        assertEquals(1L, queue.get(0).version());
    }

    static final class InMemoryApplications implements MerchantApplicationRepository {
        private final Map<Long, MerchantApplication> byId = new HashMap<>();
        private long nextId = 1;

        @Override
        public Optional<MerchantApplication> findPendingForSubject(String subjectId) {
            return byId.values().stream()
                    .filter(a -> a.subjectId().equals(subjectId))
                    .filter(a -> a.status().name().equals("PENDING"))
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
        public java.util.List<MerchantApplication> findAllPending() {
            return byId.values().stream()
                    .filter(a -> a.status().name().equals("PENDING"))
                    .sorted(java.util.Comparator.comparingLong(MerchantApplication::id))
                    .toList();
        }

        @Override
        public Optional<com.frostloom.market.merchant.ApprovedMerchant> approve(long applicationId,
                long expectedVersion) {
            MerchantApplication application = byId.get(applicationId);
            if (application == null || application.version() != expectedVersion
                    || application.status() != com.frostloom.market.merchant.ApplicationStatus.PENDING) {
                return Optional.empty();
            }
            byId.put(applicationId, new MerchantApplication(application.id(),
                    application.subjectId(), application.shopName(), application.contactPhone(),
                    com.frostloom.market.merchant.ApplicationStatus.APPROVED,
                    application.version() + 1));
            return Optional.of(new com.frostloom.market.merchant.ApprovedMerchant(applicationId,
                    applicationId));
        }

        @Override
        public boolean reject(long applicationId, long expectedVersion) {
            MerchantApplication application = byId.get(applicationId);
            if (application == null || application.version() != expectedVersion
                    || application.status() != com.frostloom.market.merchant.ApplicationStatus.PENDING) {
                return false;
            }
            byId.put(applicationId, new MerchantApplication(application.id(),
                    application.subjectId(), application.shopName(), application.contactPhone(),
                    com.frostloom.market.merchant.ApplicationStatus.REJECTED,
                    application.version() + 1));
            return true;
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
            return (int) byId.values().stream()
                    .filter(a -> a.status().name().equals("APPROVED")).count();
        }
    }
}
