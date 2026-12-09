package com.frostloom.market.edge.merchant;

import com.frostloom.market.merchant.ApplicationStatus;
import com.frostloom.market.merchant.ApprovedMerchant;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.MerchantApplication;
import com.frostloom.market.merchant.MerchantApplicationRepository;
import com.frostloom.market.merchant.MerchantApplicationService;
import com.frostloom.market.merchant.MerchantApplyCommand;
import com.frostloom.market.security.PrincipalContext;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * Onboarding endpoints. The applicant is the verified principal, never a body
 * field: the request type accepts {@code subjectId} only so a client that sends
 * one is not rejected for an unknown property, and it is ignored.
 *
 * <p>Conditional on the service bean, which is itself conditional on a
 * datasource: without a database there is nothing to apply against, and the
 * context must still boot so readiness can say so.
 */
@RestController
// Gated on the same key as the wiring: without a datasource there is no
// service bean, and a controller that required one would fail the context.
// @ConditionalOnBean is not usable here — on a component-scanned controller
// it is evaluated before the configuration beans are registered, so it
// silently removes the endpoint even when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/merchants/applications")
public class MerchantApplicationController {

    private final MerchantApplicationService service;
    private final MerchantApplicationRepository applications;

    public MerchantApplicationController(MerchantApplicationService service,
            MerchantApplicationRepository applications) {
        this.service = service;
        this.applications = applications;
    }

    public record ApplyRequest(String shopName, String contactPhone, String subjectId) {
    }

    /**
     * The application as the client renders it.
     *
     * <p>The response is the row, not its id. The console shows the id and the
     * status and gates the approve button on {@code PENDING}; a bare id decodes
     * to an object of undefined fields and the screen renders nothing, even
     * though the application was created. The status is the stored one, not a
     * guess, so a client never has to assume what the server just did.
     */
    public record ApplicationView(long applicationId, String shopName, String contactPhone,
            ApplicationStatus status, long version) {
    }

    @PostMapping
    public ResponseEntity<ApplicationView> apply(PrincipalContext principal,
            @RequestBody ApplyRequest request) {
        // The subject comes from the verified principal. request.subjectId() is
        // accepted so a client that sends one is not rejected for an unknown
        // property, and deliberately never read: a body field would let one
        // account open an application in another's name.
        long id = service.apply(principal.subjectId(),
                new MerchantApplyCommand(request.shopName(), request.contactPhone()));
        MerchantApplication stored = applications.findById(id)
                .orElseThrow(() -> new IllegalStateException("application " + id + " vanished after save"));
        return ResponseEntity.status(HttpStatus.CREATED).body(new ApplicationView(
                stored.id(), stored.shopName(), stored.contactPhone(), stored.status(), stored.version()));
    }

    /** The version the reviewer saw. */
    public record ApproveRequest(long expectedVersion) {
    }

    /** The merchant and shop the approval minted. */
    public record ApprovedMerchantView(long merchantId, long shopId) {
    }

    /**
     * Approves a pending application. Platform operators only.
     *
     * <p>Whether the caller is an operator is read from the verified principal's
     * realm roles, never from the body. The version is the one the reviewer saw:
     * two reviewers on the same stale screen must not both mint a merchant, so
     * the service's version check is what makes approval safe under
     * concurrency, and a stale one is a 409 the client can resolve by reloading.
     */
    @PostMapping("/{applicationId}/approve")
    public ResponseEntity<ApprovedMerchantView> approve(PrincipalContext principal,
            @PathVariable long applicationId, @RequestBody ApproveRequest request) {
        boolean operator = principal.platformRoles().contains("platform-operator")
                || principal.platformRoles().contains("admin");
        ApprovedMerchant approved = service.approve(applicationId,
                new Actor(principal.subjectId(), operator), request.expectedVersion());
        return ResponseEntity.ok(new ApprovedMerchantView(approved.merchantId(), approved.shopId()));
    }
}
