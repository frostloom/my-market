package com.frostloom.market.edge.account;

import com.frostloom.market.account.BillingWorkspaceClient;
import com.frostloom.market.account.BillingWorkspaceClient.WorkspaceGrant;
import com.frostloom.market.merchant.ForbiddenException;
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
 * <p>Billing is the workspace authority. Before writing a mapping, this
 * endpoint asks Billing for the verified subject's access to the named
 * workspace and accepts only an active OWNER. The workspace kind written to the
 * mapping comes from Billing's answer, so a stale or forged kind in the body
 * cannot change how Trade attributes the grant. The id remains the workspace
 * the buyer selected; ownership is checked against Billing on every write.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/me/workspaces")
public class WorkspaceMembershipController {

    private final JdbcWorkspaceMembershipStore workspaces;
    private final BillingWorkspaceClient billing;

    public WorkspaceMembershipController(JdbcWorkspaceMembershipStore workspaces,
            BillingWorkspaceClient billing) {
        this.workspaces = workspaces;
        this.billing = billing;
    }

    /** One membership, as the client states it. */
    public record AddWorkspaceRequest(long workspaceId, String workspaceKind, boolean isDefault,
            String subjectId) {
    }

    @PostMapping
    public ResponseEntity<Void> add(PrincipalContext principal,
            @RequestBody AddWorkspaceRequest request) {
        if (request.workspaceId() <= 0) {
            throw new IllegalArgumentException("workspaceId must be positive");
        }
        WorkspaceGrant grant = billing.findAccess(principal.subjectId(), request.workspaceId())
                .filter(WorkspaceGrant::isOwner)
                .orElseThrow(() -> new ForbiddenException(
                        "caller is not an active owner of workspace " + request.workspaceId()));
        workspaces.add(principal.subjectId(), request.workspaceId(), grant.kind(),
                request.isDefault());
        return ResponseEntity.status(HttpStatus.CREATED).build();
    }
}
