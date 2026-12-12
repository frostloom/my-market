package com.frostloom.market.edge.merchant;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.merchant.ShopMembershipAdminService;
import com.frostloom.market.security.PrincipalContext;
import java.util.List;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The owner's shop roster.
 *
 * <p>The actor is the verified principal. A body field is accepted only so an
 * older client is not rejected for an unknown property; it is deliberately
 * ignored and cannot attribute a membership change to another person.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/shops/{shopId}/members")
public class ShopMembershipController {

    private final ShopMembershipAdminService service;

    public ShopMembershipController(ShopMembershipAdminService service) {
        this.service = service;
    }

    public record MemberView(String subjectId, String role) {
        static MemberView of(ShopMembership membership) {
            return new MemberView(membership.subjectId(), membership.role());
        }
    }

    public record GrantRequest(String subjectId, String role, String actorSubjectId) {
    }

    @GetMapping
    public ResponseEntity<List<MemberView>> list(PrincipalContext principal,
            @PathVariable long shopId) {
        return ResponseEntity.ok(service.members(principal.subjectId(), shopId).stream()
                .map(MemberView::of).toList());
    }

    @PostMapping
    public ResponseEntity<MemberView> grant(PrincipalContext principal, @PathVariable long shopId,
            @RequestBody GrantRequest request) {
        ShopMembership granted = service.grant(principal.subjectId(), shopId,
                request.subjectId(), request.role());
        return ResponseEntity.status(HttpStatus.CREATED).body(MemberView.of(granted));
    }

    @DeleteMapping("/{subjectId}")
    public ResponseEntity<Void> revoke(PrincipalContext principal, @PathVariable long shopId,
            @PathVariable String subjectId) {
        service.revoke(principal.subjectId(), shopId, subjectId);
        return ResponseEntity.noContent().build();
    }
}
