package com.frostloom.market.merchant;

import java.util.NoSuchElementException;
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
     * Opens an application in someone else's name. Operators only.
     *
     * <p>{@link #apply} takes the applicant from the verified token, which is
     * right for a buyer applying for themselves and wrong for the platform
     * onboarding a merchant: on the operations console the token belongs to the
     * operator, so the self-service route opens an application for the
     * operator. This is the route that names the applicant.
     *
     * <p>The target subject is a body field by necessity — the operator is
     * acting for a person they are not. What keeps that from becoming an
     * impersonation hole is the role check: only a platform operator reaches
     * it, and the applicant cannot use it on themselves because the pending
     * rule applies to the named subject exactly as it does to a self-service
     * application.
     *
     * <p>The application is still PENDING: opening an account is not approving
     * it. The queue decides, exactly as for a self-service application, so one
     * person cannot both open and approve without the second act being visible.
     */
    public long applyOnBehalf(String targetSubjectId, Actor actor, MerchantApplyCommand command) {
        if (!actor.platformOperator()) {
            throw new ForbiddenException(actor.subjectId() + " is not a platform operator");
        }
        if (targetSubjectId == null || targetSubjectId.isBlank()) {
            throw new IllegalArgumentException("targetSubjectId must not be blank");
        }
        return apply(targetSubjectId, command);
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
                .orElseThrow(() -> new NoSuchElementException("unknown application " + applicationId));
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

    /**
     * The applicant's own most recent application.
     *
     * <p>The subject is an argument, never a parameter the caller names: the
     * controller passes the verified principal's, so this read cannot be used
     * to look at someone else's application.
     *
     * <p>Empty means this subject never applied — a different fact from PENDING
     * and from REJECTED, and the reason the merchant console needs the read at
     * all. Without it a merchant whose application is waiting sees only "no
     * shops" and applies again, which is a 409.
     */
    public Optional<MerchantApplication> latestFor(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
        return applications.findLatestForSubject(subjectId);
    }

    /**
     * Turns a pending application down.
     *
     * <p>Approval is not the only decision a reviewer makes. Without rejection
     * an application that should not go through — a mistyped shop name, someone
     * who applied by mistake — stays PENDING forever, and since one subject
     * holds at most one pending application, that subject can never apply
     * again. The row is moved to REJECTED rather than deleted: it is the
     * record of the decision.
     *
     * <p>The checks mirror {@link #approve}: the actor is a platform operator,
     * the version is the one the reviewer read, and the row is still PENDING.
     * The conditional write is the one that holds under concurrency.
     */
    public void reject(long applicationId, Actor actor, long expectedVersion) {
        if (!actor.platformOperator()) {
            throw new ForbiddenException(actor.subjectId() + " is not a platform operator");
        }
        MerchantApplication application = applications.findById(applicationId)
                .orElseThrow(() -> new NoSuchElementException("unknown application " + applicationId));
        if (application.version() != expectedVersion) {
            throw new OptimisticLockException(
                    "application " + applicationId + " is at version " + application.version()
                            + ", reviewer saw " + expectedVersion);
        }
        if (application.status() != ApplicationStatus.PENDING) {
            throw new IllegalStateException("application " + applicationId + " is " + application.status());
        }
        if (!applications.reject(applicationId, expectedVersion)) {
            throw new OptimisticLockException(
                    "application " + applicationId + " moved while it was being rejected");
        }
    }
}
