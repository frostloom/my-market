package com.frostloom.market.marketing;

import java.time.Instant;
import java.util.List;
import java.util.Optional;

/**
 * The buyer's view of the coupon ledger: what may be claimed, and what is held.
 *
 * <p>These are reads, not commands. The ledger's authority is
 * {@link CouponLedgerService}'s transitions; this port answers the two questions
 * a welfare page asks before it draws a button — "may I claim this template"
 * and "what do I hold" — and nothing else.
 *
 * <p>Both answers are computed against the clock the caller passes, not against
 * the status column alone. A template's validity window and an instance's
 * expiry are timestamps, and the status column is only rewritten when something
 * reads the clock; a view that trusted it would offer a claim the ledger refuses
 * and show a coupon the checkout refuses.
 */
public interface CouponWelfare {

    /**
     * Every active template, with whether this subject may claim it now.
     *
     * <p>A template is listed even when it is not claimable, so the page can say
     * why: already held, out of its window, or its budget is spent. Hiding it
     * would leave the buyer unable to tell "sold out" from "you already have
     * one".
     */
    List<Offer> offers(String subjectId, Instant now);

    /** The instances this subject holds, newest first. */
    List<Owned> ownedBy(String subjectId, Instant now);

    /**
     * One instance, if it is the subject's.
     *
     * <p>Used by the claim to read back what it just wrote — or, on a replay,
     * the instance it wrote earlier, whose status may have moved since. The
     * subject is part of the lookup, not a check after it: a coupon id from a
     * request body must not be able to name someone else's coupon.
     */
    Optional<Owned> owned(String subjectId, long instanceId, Instant now);

    /**
     * A template and this subject's standing against it.
     *
     * @param templateId the id a claim names
     * @param title the template's name, as the page shows it
     * @param discountCents what one instance is worth
     * @param claimedBySubject whether the subject is already at the template's
     *     per-subject limit
     * @param claimable whether a claim right now would be accepted
     */
    record Offer(long templateId, String title, long discountCents, boolean claimedBySubject,
            boolean claimable) {
    }

    /**
     * One coupon the subject holds.
     *
     * @param instanceId the id checkout locks; not the template's id
     * @param templateId the template it was issued under
     * @param title the template's name at read time
     * @param status AVAILABLE, LOCKED, REDEEMED, EXPIRED or VOIDED, with an
     *     AVAILABLE instance past its expiry reported as EXPIRED
     * @param discountCents what it is worth, from the template
     */
    record Owned(long instanceId, long templateId, String title, String status,
            long discountCents) {
    }
}
