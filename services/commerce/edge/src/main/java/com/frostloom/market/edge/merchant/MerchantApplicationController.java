package com.frostloom.market.edge.merchant;

import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.ApprovedMerchant;
import com.frostloom.market.merchant.MerchantApplication;
import com.frostloom.market.merchant.MerchantApplicationService;
import com.frostloom.market.merchant.MerchantApplyCommand;
import com.frostloom.market.security.PrincipalContext;
import java.util.List;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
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
 * <p>Approval and the queue are the platform's: whether the caller is an
 * operator is read from the verified principal's realm roles, and the service
 * refuses anyone else. The version the reviewer saw travels with the approval,
 * so a stale screen loses instead of minting a second merchant.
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

    public MerchantApplicationController(MerchantApplicationService service) {
        this.service = service;
    }

    public record ApplyRequest(String shopName, String contactPhone, String subjectId) {
    }

    /** The version the reviewer saw, and nothing else: the actor is the token. */
    public record ApproveRequest(long expectedVersion, String subjectId) {
    }

    /**
     * An operator opening an application in a merchant's name.
     *
     * <p>{@code subjectId} is the merchant's own realm subject — the only
     * request in this controller where a body-supplied subject is read, and
     * only because the caller is acting for someone else. The operator check in
     * the service is what makes that safe.
     */
    public record OnBehalfRequest(String subjectId, String shopName, String contactPhone) {
    }

    @PostMapping
    public ResponseEntity<Long> apply(PrincipalContext principal, @RequestBody ApplyRequest request) {
        // The subject comes from the verified principal. request.subjectId() is
        // accepted so a client that sends one is not rejected for an unknown
        // property, and deliberately never read: a body field would let one
        // account open an application in another's name.
        long id = service.apply(principal.subjectId(),
                new MerchantApplyCommand(request.shopName(), request.contactPhone()));
        return ResponseEntity.status(HttpStatus.CREATED).body(id);
    }

    /**
     * Opens an application in a merchant's name. Operators only.
     *
     * <p>The route above takes the applicant from the token, which on this
     * console is the operator: using it to onboard a merchant would open the
     * operator's own shop. This one names the applicant, and the operator check
     * is what keeps the body field from becoming an impersonation hole.
     *
     * <p>The result is still PENDING — opening an account is not approving it.
     */
    @PostMapping("/on-behalf")
    public ResponseEntity<Long> applyOnBehalf(PrincipalContext principal,
            @RequestBody OnBehalfRequest request) {
        long id = service.applyOnBehalf(request.subjectId(), actor(principal),
                new MerchantApplyCommand(request.shopName(), request.contactPhone()));
        return ResponseEntity.status(HttpStatus.CREATED).body(id);
    }

    /**
     * The queue of applications waiting for a decision.
     *
     * <p>Without this an operator could only approve an id they were told out of
     * band, which is not a review queue. Operators only; the service refuses
     * anyone else.
     */
    @GetMapping
    public ResponseEntity<List<ApplicationView>> pending(PrincipalContext principal) {
        return ResponseEntity.ok(service.pending(actor(principal)).stream()
                .map(ApplicationView::of).toList());
    }

    /**
     * The caller's own application, whatever its status.
     *
     * <p>This is the read the merchant console needs while it has no shop yet.
     * A pending application and a rejected one both leave the shop list empty,
     * and without this route they are indistinguishable from never having
     * applied — the merchant's only option is to submit again, which the
     * one-pending-application rule answers with a 409.
     *
     * <p>The subject comes from the verified principal and nowhere else: there
     * is no path variable or query to name someone else. 204 means this subject
     * never applied, which is a fact the console renders as the form, not an
     * error.
     *
     * <p>Declared before the id-shaped routes only for readability — Spring
     * matches {@code /mine} literally, so it cannot be read as an id.
     */
    @GetMapping("/mine")
    public ResponseEntity<ApplicationView> mine(PrincipalContext principal) {
        return service.latestFor(principal.subjectId())
                .map(application -> ResponseEntity.ok(ApplicationView.of(application)))
                .orElseGet(() -> ResponseEntity.noContent().build());
    }

    /**
     * Approves a pending application and mints its merchant and shop.
     *
     * <p>{@code expectedVersion} is the version the reviewer read. A stale one
     * is refused, so two reviewers on one screen cannot both mint a merchant.
     */
    @PostMapping("/{applicationId}/approve")
    public ResponseEntity<ApprovedMerchantView> approve(PrincipalContext principal,
            @PathVariable long applicationId, @RequestBody ApproveRequest request) {
        ApprovedMerchant approved = service.approve(applicationId, actor(principal),
                request.expectedVersion());
        return ResponseEntity.ok(new ApprovedMerchantView(applicationId, approved.merchantId(),
                approved.shopId()));
    }

    /**
     * Turns a pending application down.
     *
     * <p>Approval is not the only decision. Without this route a mistaken or
     * mistyped application stays pending forever, and because one subject holds
     * at most one pending application, that subject can never apply again —
     * there is no screen and no command that frees them. The row is kept as
     * REJECTED rather than deleted.
     */
    @PostMapping("/{applicationId}/reject")
    public ResponseEntity<Void> reject(PrincipalContext principal,
            @PathVariable long applicationId, @RequestBody ApproveRequest request) {
        service.reject(applicationId, actor(principal), request.expectedVersion());
        return ResponseEntity.ok().build();
    }

    /**
     * The acting identity, derived from the verified token.
     *
     * <p>{@code platformOperator} comes from the realm roles and nowhere else.
     * The service takes this decision as an {@link Actor}; it never re-derives
     * it and never reads a body field to make it.
     */
    private static Actor actor(PrincipalContext principal) {
        return new Actor(principal.subjectId(), principal.roleSet().contains("platform-operator")
                || principal.roleSet().contains("admin"));
    }

    /**
     * An application as the operator's queue shows it.
     *
     * <p>{@code subjectId} is included because the operator's decision is about
     * a person: two applications can share a shop name, and a phone number does
     * not identify an account. It is the applicant's own subject, which the
     * queue already shows to operators only.
     */
    public record ApplicationView(long applicationId, String subjectId, String shopName,
            String contactPhone, String status, long version) {

        static ApplicationView of(MerchantApplication application) {
            return new ApplicationView(application.id(), application.subjectId(),
                    application.shopName(), application.contactPhone(), application.status().name(),
                    application.version());
        }
    }

    /** What the approval minted. The shop id is what the merchant drafts against. */
    public record ApprovedMerchantView(long applicationId, long merchantId, long shopId) {
    }
}
