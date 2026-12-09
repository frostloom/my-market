package com.frostloom.market.merchant;

import java.util.Optional;

/**
 * The onboarding state machine.
 *
 * <p>Kept deliberately small: it owns the rules a reviewer would otherwise have
 * to re-derive from the schema, and it depends on ports rather than on Spring
 * or a mapper, so the rules are unit-testable without a database.
 *
 * <p>Every method takes the acting subject as an argument rather than reading
 * it from the command. The command carries no subject, so a forged body cannot
 * name a different applicant; the caller passes the verified principal.
 */
public final class MerchantApplicationService {

    private final MerchantApplicationRepository applications;

    public MerchantApplicationService(MerchantApplicationRepository applications) {
        this.applications = applications;
    }

    /**
     * Opens a pending application for a subject.
     *
     * <p>One subject holds at most one pending application. Without this guard a
     * double-submit becomes two merchants after two approvals, and the subject
     * owns two shops that were meant to be one.
     */
    public long apply(String subjectId, MerchantApplyCommand command) {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
        Optional<MerchantApplication> pending = applications.findPendingForSubject(subjectId);
        if (pending.isPresent()) {
            throw new IllegalStateException(
                    "subject " + subjectId + " already has pending application " + pending.get().id());
        }
        return applications.save(new MerchantApplication(
                0L, subjectId, command.shopName(), command.contactPhone(),
                ApplicationStatus.PENDING, 1L)).id();
    }

    /**
     * Approves a pending application and mints the merchant and shop.
     *
     * <p>The actor must be a platform operator, and the version must be the one
     * the reviewer saw. Two reviewers acting on the same stale screen must not
     * both mint a merchant, so the version check is what makes approval safe
     * under concurrency.
     *
     * <p>The mint itself is the repository's transaction: the status flip, the
     * merchant, the shop and the owner's membership commit together or not at
     * all. The service decides whether this caller may act; the store decides
     * whether the row is still the one they saw.
     */
    public ApprovedMerchant approve(long applicationId, Actor actor, long expectedVersion) {
        if (!actor.platformOperator()) {
            throw new ForbiddenException(actor.subjectId() + " is not a platform operator");
        }
        MerchantApplication application = applications.findById(applicationId)
                .orElseThrow(() -> new IllegalArgumentException("unknown application " + applicationId));
        if (application.version() != expectedVersion) {
            throw new OptimisticLockException(
                    "application " + applicationId + " is at version " + application.version()
                            + ", reviewer saw " + expectedVersion);
        }
        if (application.status() != ApplicationStatus.PENDING) {
            throw new IllegalStateException("application " + applicationId + " is " + application.status());
        }
        // The read above is the friendly refusal; the conditional write below is
        // the one that holds under concurrency, because another reviewer can
        // move the row between the two.
        return applications.approve(applicationId, expectedVersion)
                .orElseThrow(() -> new OptimisticLockException(
                        "application " + applicationId + " moved while it was being approved"));
    }

    /** The applications waiting for a decision, oldest first. Operators only. */
    public java.util.List<MerchantApplication> pending(Actor actor) {
        if (!actor.platformOperator()) {
            throw new ForbiddenException(actor.subjectId() + " is not a platform operator");
        }
        return applications.findAllPending();
    }
}
