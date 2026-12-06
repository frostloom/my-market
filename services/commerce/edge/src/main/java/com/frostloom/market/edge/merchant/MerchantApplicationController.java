package com.frostloom.market.edge.merchant;

import com.frostloom.market.merchant.MerchantApplicationService;
import com.frostloom.market.merchant.MerchantApplyCommand;
import com.frostloom.market.security.PrincipalContext;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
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

    public MerchantApplicationController(MerchantApplicationService service) {
        this.service = service;
    }

    public record ApplyRequest(String shopName, String contactPhone, String subjectId) {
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
}
