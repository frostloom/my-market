package com.frostloom.market.account;

/**
 * A subject's membership in an AI workspace.
 *
 * <p>A workspace is a billing and isolation unit — API keys, balance, plan and
 * invoices — not an ownership unit. A plain customer buying physical goods
 * needs no workspace at all, which is why this is a separate record rather
 * than a field on {@link CustomerProfile}.
 */
public record AiWorkspaceMembership(String subjectId, String workspaceId, String workspaceKind) {

    public AiWorkspaceMembership {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
        if (workspaceId == null || workspaceId.isBlank()) {
            throw new IllegalArgumentException("workspaceId must not be blank");
        }
        if (!"PERSONAL".equals(workspaceKind) && !"ORGANIZATION".equals(workspaceKind)) {
            throw new IllegalArgumentException("workspaceKind must be PERSONAL or ORGANIZATION");
        }
    }
}
