package com.frostloom.market.merchant;

import java.util.List;
import java.util.Optional;

/** Persistence port for onboarding applications. */
public interface MerchantApplicationRepository {

    Optional<MerchantApplication> findPendingForSubject(String subjectId);

    /**
     * The subject's most recent application, whatever its status.
     *
     * <p>Not {@link #findPendingForSubject}: a rejected or approved row is still
     * the answer the applicant needs. The applicant's console has no other way
     * to tell "waiting for review" from "turned down" from "never applied" —
     * all three look like an empty shop list.
     *
     * <p>Newest by id, because a subject who was rejected and resubmitted holds
     * two rows and the screen must show the one that is waiting.
     */
    Optional<MerchantApplication> findLatestForSubject(String subjectId);

    Optional<MerchantApplication> findById(long id);

    /** The operator's queue: everything still waiting, oldest first. */
    List<MerchantApplication> findAllPending();

    /**
     * Approves the application and provisions what the approval promises.
     *
     * <p>One transaction, because the rows are one fact: an application marked
     * APPROVED whose merchant, shop or owner membership did not commit would
     * leave the applicant holding a shop id no product command recognises.
     *
     * <p>The transition is conditional on {@code expectedVersion} and on the
     * current status. A stale reviewer, a redelivered request or a second click
     * matches no row and writes nothing — a merchant and a shop are exactly the
     * rows a double approval would duplicate. An empty answer is that refusal,
     * not a missing application; {@link #findById} is how the caller tells them
     * apart before calling.
     *
     * @return the minted merchant and shop, or empty when the row had moved
     */
    Optional<ApprovedMerchant> approve(long applicationId, long expectedVersion);

    /**
     * Turns a pending application down.
     *
     * <p>Same conditional transition as {@link #approve}, minus the mint: a
     * stale reviewer or an already-decided row matches nothing. Nothing is
     * deleted — the application is the record of the decision.
     *
     * @return whether the row was still PENDING at {@code expectedVersion}
     */
    boolean reject(long applicationId, long expectedVersion);

    /**
     * Inserts or updates the row and returns the stored form.
     *
     * <p>The id is allocated by the store, so the returned record — not the
     * argument — is the authoritative one. A service that returned the id it
     * passed in would report 0 on a fresh insert.
     */
    MerchantApplication save(MerchantApplication application);

    int countApplicationsFor(String subjectId);

    int countApproved();
}
