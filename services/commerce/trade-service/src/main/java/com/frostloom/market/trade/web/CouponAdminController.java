package com.frostloom.market.trade.web;

import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.marketing.CouponAdminRepository;
import com.frostloom.market.marketing.CouponAdminRepository.CreateTemplate;
import com.frostloom.market.marketing.CouponAdminRepository.Instance;
import com.frostloom.market.marketing.CouponAdminRepository.LedgerEntry;
import com.frostloom.market.marketing.CouponAdminRepository.Template;
import com.frostloom.market.security.PrincipalContext;
import java.time.Instant;
import java.util.List;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/**
 * Platform-operator coupon operations: template creation, activation/stop and
 * instance movement visibility.
 */
@RestController
@org.springframework.context.annotation.Conditional(
        com.frostloom.market.trade.CouponLedgerConfigured.class)
@RequestMapping("/api/coupons")
public class CouponAdminController {

    private final CouponAdminRepository coupons;

    public CouponAdminController(CouponAdminRepository coupons) {
        this.coupons = coupons;
    }

    @GetMapping("/templates")
    public ResponseEntity<List<Template>> templates(PrincipalContext principal) {
        requireOperator(principal);
        return ResponseEntity.ok(coupons.templates());
    }

    @PostMapping("/templates")
    public ResponseEntity<Template> createTemplate(PrincipalContext principal,
            @RequestBody CreateTemplateRequest request) {
        requireOperator(principal);
        if (request.name() == null || request.name().isBlank()) {
            throw new IllegalArgumentException("name is required");
        }
        long discountCents = request.discountCents() == null ? 0L : request.discountCents();
        int perSubjectLimit = request.perSubjectLimit() == null ? 1 : request.perSubjectLimit();
        int totalBudget = request.totalBudget() == null ? 0 : request.totalBudget();
        if (discountCents < 0 || perSubjectLimit <= 0 || totalBudget < 0) {
            throw new IllegalArgumentException(
                    "discountCents and totalBudget must not be negative; perSubjectLimit must be positive");
        }
        Instant validFrom = parseInstant(request.validFrom(), "validFrom");
        Instant validUntil = parseInstant(request.validUntil(), "validUntil");
        if (!validUntil.isAfter(validFrom)) {
            throw new IllegalArgumentException("validUntil must be after validFrom");
        }
        long id = coupons.createTemplate(new CreateTemplate(request.name(), discountCents,
                perSubjectLimit, totalBudget, validFrom, validUntil,
                Boolean.TRUE.equals(request.compensable())));
        return ResponseEntity.status(HttpStatus.CREATED).body(coupons.template(id));
    }

    @PostMapping("/templates/{templateId}/status")
    public ResponseEntity<Template> changeStatus(PrincipalContext principal,
            @PathVariable long templateId, @RequestBody StatusRequest request) {
        requireOperator(principal);
        if (request.status() == null || (!request.status().equals("ACTIVE")
                && !request.status().equals("STOPPED"))) {
            throw new IllegalArgumentException("status must be ACTIVE or STOPPED");
        }
        return ResponseEntity.ok(coupons.changeStatus(templateId, request.status()));
    }

    @GetMapping("/instances")
    public ResponseEntity<List<Instance>> instances(PrincipalContext principal,
            @RequestParam(required = false) Long templateId,
            @RequestParam(required = false) String status,
            @RequestParam(defaultValue = "100") int limit) {
        requireOperator(principal);
        return ResponseEntity.ok(coupons.instances(templateId, status, limit));
    }

    @GetMapping("/instances/{couponId}/ledger")
    public ResponseEntity<List<LedgerEntry>> ledger(PrincipalContext principal,
            @PathVariable long couponId) {
        requireOperator(principal);
        return ResponseEntity.ok(coupons.ledger(couponId));
    }

    private static void requireOperator(PrincipalContext principal) {
        if (!principal.roleSet().contains("platform-operator")
                && !principal.roleSet().contains("admin")) {
            throw new ForbiddenException(principal.subjectId()
                    + " is not a platform operator; only an operator may manage coupons");
        }
    }

    private static Instant parseInstant(String value, String name) {
        if (value == null || value.isBlank()) {
            throw new IllegalArgumentException(name + " is required");
        }
        try {
            return Instant.parse(value.trim());
        } catch (java.time.format.DateTimeParseException invalid) {
            throw new IllegalArgumentException(name + " must be an ISO-8601 instant");
        }
    }

    public record CreateTemplateRequest(String name, Long discountCents, Integer perSubjectLimit,
            Integer totalBudget, String validFrom, String validUntil, Boolean compensable) {
    }

    public record StatusRequest(String status) {
    }
}
