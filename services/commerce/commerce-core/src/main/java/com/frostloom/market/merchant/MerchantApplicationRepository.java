package com.frostloom.market.merchant;

import java.util.Optional;

/** Persistence port for onboarding applications. */
public interface MerchantApplicationRepository {

    Optional<MerchantApplication> findPendingForSubject(String subjectId);

    Optional<MerchantApplication> findById(long id);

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
