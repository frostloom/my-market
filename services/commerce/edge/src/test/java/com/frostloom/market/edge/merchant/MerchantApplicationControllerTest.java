package com.frostloom.market.edge.merchant;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.merchant.ApplicationStatus;
import com.frostloom.market.merchant.MerchantApplicationRepository;
import com.frostloom.market.merchant.MerchantApplication;
import com.frostloom.market.merchant.MerchantApplicationService;
import com.frostloom.market.merchant.ShopMembershipRepository;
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
    private final MerchantApplicationService service =
            new MerchantApplicationService(applications, new InMemoryMemberships());
    private final MerchantApplicationController controller =
            new MerchantApplicationController(service, applications);

    private static PrincipalContext principal(String subjectId) {
        return new PrincipalContext(subjectId, "https://issuer.example/realms/my-market",
                List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    @Test
    void appliesForTheVerifiedSubject() {
        long id = controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null))
                .getBody().applicationId();

        assertEquals(1, applications.countApplicationsFor("subject-1"));
        assertEquals(id, applications.findPendingForSubject("subject-1").orElseThrow().id());
    }

    /**
     * Fails if the controller answers with an id instead of the row. The
     * console renders the returned status and gates its approve button on it,
     * so the body has to be the application the server stored.
     */
    @Test
    void answersWithTheStoredApplication() {
        var view = controller.apply(principal("subject-1"),
                new MerchantApplicationController.ApplyRequest("林记百货", "13800000000", null)).getBody();

        assertEquals("林记百货", view.shopName());
        assertEquals(ApplicationStatus.PENDING, view.status());
        assertEquals(1L, view.version());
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

    /** The membership store the approval writes the owner's role into. */
    static final class InMemoryMemberships implements ShopMembershipRepository {
        private final Map<Long, com.frostloom.market.account.ShopMembership> rows = new HashMap<>();

        @Override
        public Optional<com.frostloom.market.account.ShopMembership> find(String subjectId, long shopId) {
            return Optional.ofNullable(rows.get(shopId))
                    .filter(row -> row.subjectId().equals(subjectId));
        }

        @Override
        public void grant(com.frostloom.market.account.ShopMembership membership) {
            rows.put(membership.shopId(), membership);
        }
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
            return (int) byId.values().stream()
                    .filter(a -> a.status().name().equals("APPROVED")).count();
        }
    }
}
