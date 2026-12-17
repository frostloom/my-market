package com.frostloom.market.governance;

import com.frostloom.market.account.ShopMembership;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.ShopMembershipRepository;
import java.util.Optional;

/**
 * Reports against reviews and messages.
 *
 * <p><b>Evidence is captured, not read later.</b> Submitting a report takes an
 * immutable reference to the content version the reporter saw. Adjudicating
 * against the live row would let an edit after the report change what the
 * adjudicator is judging.
 *
 * <p><b>The state machine is explicit.</b> submitted → in_review →
 * actioned/rejected → appealed → closed. A command that does not match the
 * report's current state is refused rather than coerced, so a late command
 * cannot skip a step or revive a closed case.
 *
 * <p><b>Adjudication is the platform's.</b> Only a platform operator may claim,
 * decide or close, and an operator who is a member of the reported shop is
 * excluded: the seller cannot judge a complaint about itself. Every platform
 * step is audited; the reporter's own submit is recorded too, because the audit
 * must show who opened the case.
 */
import java.util.NoSuchElementException;

public final class ReportService {

    private final ReportRepository reports;
    private final EvidenceStore evidence;
    private final ShopMembershipRepository memberships;
    private final AuditTrail audit;

    public ReportService(ReportRepository reports, EvidenceStore evidence,
            ShopMembershipRepository memberships, AuditTrail audit) {
        this.reports = reports;
        this.evidence = evidence;
        this.memberships = memberships;
        this.audit = audit;
    }

    /** One case, as its reporter or a platform operator may read it. */
    public Optional<Report> find(long reportId) {
        return reports.find(reportId);
    }

    /**
     * The reporter's own cases, every status.
     *
     * <p>A reporter can see their case after it is closed, and can see that an
     * appeal moved it; hiding closed rows would make the case vanish the moment
     * it was decided, which is exactly when the reporter needs to read it.
     */
    public java.util.List<Report> byReporter(String reporterSubjectId) {
        requireSubject(reporterSubjectId);
        return reports.findByReporter(reporterSubjectId);
    }

    /**
     * The platform's queue: every case that is not closed.
     *
     * <p>Operators only. An operator who is a member of the reported shop is
     * <em>not</em> excluded from reading the queue — the exclusion applies to
     * adjudicating that case, and a queue that hid rows would let a case be
     * silently starved by whoever happened to belong to the shop. The refusal
     * happens per case, at the command.
     */
    public java.util.List<Report> openQueue(Actor actor) {
        requirePlatformOperator(actor);
        return reports.findOpen();
    }

    /**
     * Files a report, capturing the evidence reference at this moment.
     *
     * <p>The command key returns the original report on a retry; the same
     * reporter filing the same reason against the same object while an earlier
     * case is open is refused, because one complaint is one case.
     */
    public long submit(String reporterSubjectId, String targetType, long targetId, long shopId,
            String reason, long contentVersion, String idemKey) {
        requireSubject(reporterSubjectId);
        Optional<Long> replay = reports.findByCommandKey(reporterSubjectId, targetType, targetId,
                reason, idemKey);
        if (replay.isPresent()) {
            return replay.get();
        }
        if (reports.existsOpenFor(reporterSubjectId, targetType, targetId, reason)) {
            throw new IllegalStateException(reporterSubjectId + " already has an open report of "
                    + targetType + " " + targetId + " for " + reason);
        }
        String evidenceRef = evidence.snapshot(targetType, targetId, contentVersion);
        long targetShopId = evidence.shopIdFor(targetType, targetId);
        if (targetShopId <= 0) {
            throw new IllegalArgumentException("reported " + targetType + " " + targetId
                    + " has no shop");
        }
        long reportId = reports.insert(new Report(0L, reporterSubjectId, targetType, targetId,
                targetShopId, reason, evidenceRef, Report.SUBMITTED, idemKey));
        audit.record(new AuditTrail.Entry(reporterSubjectId, "report", reportId, "report.submit",
                reason));
        return reportId;
    }

    /** Moves a submitted report into review. Platform only, excluding the shop. */
    public void claimForReview(long reportId, Actor actor) {
        requireImpartialOperator(reportId, actor);
        move(reportId, Report.SUBMITTED, Report.IN_REVIEW, actor.subjectId(), "report.claim", null);
    }

    /** Records an actioned decision. Platform only, excluding the shop. */
    public void action(long reportId, Actor actor, String detail) {
        requireImpartialOperator(reportId, actor);
        move(reportId, Report.IN_REVIEW, Report.ACTIONED, actor.subjectId(), "report.action", detail);
    }

    /** Records a rejection. Platform only, excluding the shop. */
    public void reject(long reportId, Actor actor, String reason) {
        requireImpartialOperator(reportId, actor);
        move(reportId, Report.IN_REVIEW, Report.REJECTED, actor.subjectId(), "report.reject", reason);
    }

    /**
     * Appeals a decided report.
     *
     * <p>Only the reporter may appeal: an appeal is their own challenge to the
     * decision. A stranger filing it would move someone else's case, block its
     * closure and put their name in the audit trail. A decided case is the
     * precondition.
     */
    public void appeal(long reportId, String subjectId, String reason) {
        requireSubject(subjectId);
        Report report = requireReport(reportId);
        if (!report.reporterSubjectId().equals(subjectId)) {
            throw new ForbiddenException(subjectId + " did not file report " + reportId);
        }
        if (!Report.ACTIONED.equals(report.status()) && !Report.REJECTED.equals(report.status())) {
            throw new IllegalStateException("report " + reportId + " is " + report.status()
                    + " and has no decision to appeal");
        }
        if (!reports.move(reportId, report.status(), Report.APPEALED)) {
            throw new IllegalStateException("report " + reportId + " moved while appealing");
        }
        audit.record(new AuditTrail.Entry(subjectId, "report", reportId, "report.appeal", reason));
    }

    /** Closes a report. Platform only, excluding the shop. */
    public void close(long reportId, Actor actor) {
        requireImpartialOperator(reportId, actor);
        Report report = requireReport(reportId);
        if (!reports.move(reportId, report.status(), Report.CLOSED)) {
            throw new IllegalStateException("report " + reportId + " moved while closing");
        }
        audit.record(new AuditTrail.Entry(actor.subjectId(), "report", reportId, "report.close",
                null));
    }

    /**
     * The case's audit trail, oldest first.
     *
     * <p>Its reporter and platform operators only. The trail names every actor
     * and decision — including the reporter's own submit — and it is the record
     * an appeal is argued from. A merchant sees nothing: the shop is the subject
     * of the case, not a party to its handling.
     */
    public java.util.List<AuditTrail.Entry> timeline(long reportId, String subjectId,
            boolean platformOperator) {
        Report report = requireReport(reportId);
        if (!platformOperator && !report.reporterSubjectId().equals(subjectId)) {
            throw new ForbiddenException(subjectId + " may not read report " + reportId
                    + "'s timeline");
        }
        return audit.entriesFor("report", reportId);
    }

    private void move(long reportId, String from, String to, String actorSubjectId, String action,
            String detail) {
        Report report = requireReport(reportId);
        if (!report.status().equals(from)) {
            throw new IllegalStateException("report " + reportId + " is " + report.status()
                    + ", not " + from);
        }
        if (!reports.move(reportId, from, to)) {
            throw new IllegalStateException("report " + reportId + " moved while " + action);
        }
        audit.record(new AuditTrail.Entry(actorSubjectId, "report", reportId, action, detail));
    }

    /**
     * A platform operator who is not a member of the reported shop.
     *
     * <p>The platform flag alone is not enough: an operator who owns the shop
     * being reported is judging their own case.
     */
    private void requireImpartialOperator(long reportId, Actor actor) {
        requirePlatformOperator(actor);
        Report report = requireReport(reportId);
        Optional<ShopMembership> membership = memberships.find(actor.subjectId(), report.shopId());
        if (membership.isPresent()) {
            throw new ForbiddenException(actor.subjectId() + " is a member of shop "
                    + report.shopId() + " and cannot adjudicate its own report");
        }
    }

    /** The platform flag alone. Reading the queue is not judging a case. */
    private static void requirePlatformOperator(Actor actor) {
        if (!actor.platformOperator()) {
            throw new ForbiddenException(actor.subjectId() + " is not a platform operator");
        }
    }

    private Report requireReport(long reportId) {
        return reports.find(reportId)
                .orElseThrow(() -> new NoSuchElementException("no report " + reportId));
    }

    private static void requireSubject(String subjectId) {
        if (subjectId == null || subjectId.isBlank()) {
            throw new IllegalArgumentException("subjectId must not be blank");
        }
    }
}
