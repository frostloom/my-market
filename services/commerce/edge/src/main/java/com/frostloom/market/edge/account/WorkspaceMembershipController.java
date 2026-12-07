package com.frostloom.market.edge.account;

import com.frostloom.market.security.PrincipalContext;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The buyer's AI workspace membership.
 *
 * <p>The subject is the verified principal; {@code subjectId} in the body is
 * accepted so a client that sends one is not rejected for an unknown property,
 * and never read. A membership row decides which tenant an AI purchase is
 * credited to, so a body field would let one account choose another's.
 *
 * <p>The workspace id is the Billing tenant. In this release the caller names
 * it — the AI portal's workspace is the authority that issued it — and the
 * record is the mapping Trade resolves against. When the AI portal exposes a
 * membership read, this endpoint's input becomes a reference to that row rather
 * than a bare id.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/me/workspaces")
public class WorkspaceMembershipController {

    private final JdbcWorkspaceMembershipStore workspaces;

    public WorkspaceMembershipController(JdbcWorkspaceMembershipStore workspaces) {
        this.workspaces = workspaces;
    }

    /** One membership, as the client states it. */
    public record AddWorkspaceRequest(long workspaceId, String workspaceKind, boolean isDefault,
            String subjectId) {
    }

    @PostMapping
    public ResponseEntity<Void> add(PrincipalContext principal,
            @RequestBody AddWorkspaceRequest request) {
        workspaces.add(principal.subjectId(), request.workspaceId(), request.workspaceKind(),
                request.isDefault());
        return ResponseEntity.status(HttpStatus.CREATED).build();
    }
}
