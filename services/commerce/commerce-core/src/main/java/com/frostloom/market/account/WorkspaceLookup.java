package com.frostloom.market.account;

import java.util.List;

/**
 * Answers which workspaces a subject belongs to.
 *
 * <p>The lookup is scoped by subject: asking about a different subject must
 * never return this subject's workspaces, because the caller is often holding
 * a subject id from a verified token and a workspace id from a request body.
 * Only the verified subject decides what comes back.
 */
public final class WorkspaceLookup {

    private final List<AiWorkspaceMembership> memberships;

    public WorkspaceLookup(List<AiWorkspaceMembership> memberships) {
        this.memberships = List.copyOf(memberships);
    }

    public List<AiWorkspaceMembership> forSubject(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            return List.of();
        }
        return memberships.stream()
                .filter(m -> m.subjectId().equals(subjectId))
                .toList();
    }
}
