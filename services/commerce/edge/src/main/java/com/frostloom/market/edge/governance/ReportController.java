package com.frostloom.market.edge.governance;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.governance.EvidenceStore;
import com.frostloom.market.governance.EvidenceStore.EvidenceContent;
import com.frostloom.market.governance.Report;
import com.frostloom.market.governance.ReportService;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.security.PrincipalContext;
import java.util.List;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * Reports against reviews and messages.
 *
 * <p>Three audiences, three different rights, and the route names each one
 * rather than inferring it from a body:
 *
 * <ul>
 *   <li>any signed-in buyer files a report and reads their own cases;
 *   <li>the reporter appeals a decision, because an appeal is their challenge;
 *   <li>the platform claims, decides, rejects and closes, and reads the queue.
 * </ul>
 *
 * <p>The reporter's subject is the verified token, never a body field. Whether
 * a caller is an operator is the token's realm role, and the service refuses an
 * operator who belongs to the reported shop — the seller cannot judge a
 * complaint about itself.
 *
 * <p>The shop id is part of the report, not the request body: it is the shop
 * that sold the reviewed line or hosted the message, and a caller naming one
 * could otherwise pick which operator is excluded from judging.
 *
 * <p>This lives in the edge rather than trade-service because a report is not
 * keyed by a Trade fact. Its content lives in the core schema the edge already
 * owns, and its target is identified by the reporter's own reading of it.
 */
@RestController
// Gated on the same key as the wiring: without a datasource there is no
// service bean, and a controller that required one would fail the context.
// @ConditionalOnBean is not usable here — on a component-scanned controller
// it is evaluated before the configuration beans are registered, so it
// silently removes the endpoint even when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/reports")
public class ReportController {

    private final ReportService reports;
    private final EvidenceStore evidence;

    public ReportController(ReportService reports, EvidenceStore evidence) {
        this.reports = reports;
        this.evidence = evidence;
    }

    /**
     * Files a report against a review or a message.
     *
     * <p>{@code contentVersion} is the version of the content the reporter saw.
     * The evidence reference is captured from it now; adjudicating later reads
     * the captured reference, so an edit after the report cannot change what
     * the adjudicator sees.
     */
    @PostMapping
    public ResponseEntity<ReportView> submit(PrincipalContext principal,
            @RequestBody SubmitRequest request) {
        String operationId = request.operationId();
        if (operationId == null || operationId.isBlank()) {
            throw new IllegalArgumentException("a report needs the client's operation id");
        }
        String targetType = request.targetType();
        if (targetType == null || targetType.isBlank()) {
            throw new IllegalArgumentException("a report needs a target type");
        }
        String reason = request.reason();
        if (reason == null || reason.isBlank()) {
            throw new IllegalArgumentException("a report needs a reason");
        }
        long reportId = reports.submit(principal.subjectId(), targetType, request.targetId(),
                request.shopId(), reason, request.contentVersion(), operationId);
        return ResponseEntity.status(HttpStatus.CREATED).body(ReportView.of(require(reportId)));
    }

    /** The reporter's own cases, every status. */
    @GetMapping("/me")
    public ResponseEntity<List<ReportView>> mine(PrincipalContext principal) {
        return ResponseEntity.ok(reports.byReporter(principal.subjectId()).stream()
                .map(ReportView::of).toList());
    }

    /**
     * The platform's queue: every case that is not closed.
     *
     * <p>Operators only. A closed case is not work, and an appealed one is —
     * the appeal is what reopens the decision for a second look.
     */
    @GetMapping("/queue")
    public ResponseEntity<List<ReportView>> queue(PrincipalContext principal) {
        return ResponseEntity.ok(reports.openQueue(actor(principal)).stream()
                .map(ReportView::of).toList());
    }

    /**
     * Claims a submitted case for review. Platform only, excluding the shop.
     */
    @PostMapping("/{reportId}/claim")
    public ResponseEntity<ReportView> claim(PrincipalContext principal,
            @PathVariable long reportId) {
        reports.claimForReview(reportId, actor(principal));
        return ResponseEntity.ok(ReportView.of(require(reportId)));
    }

    /** Records an actioned decision. Platform only, excluding the shop. */
    @PostMapping("/{reportId}/action")
    public ResponseEntity<ReportView> action(PrincipalContext principal,
            @PathVariable long reportId, @RequestBody DecisionRequest request) {
        reports.action(reportId, actor(principal), request.detail());
        return ResponseEntity.ok(ReportView.of(require(reportId)));
    }

    /** Records a rejection. Platform only, excluding the shop. */
    @PostMapping("/{reportId}/reject")
    public ResponseEntity<ReportView> reject(PrincipalContext principal,
            @PathVariable long reportId, @RequestBody DecisionRequest request) {
        reports.reject(reportId, actor(principal), request.detail());
        return ResponseEntity.ok(ReportView.of(require(reportId)));
    }

    /**
     * Appeals a decided case. The reporter only.
     *
     * <p>A stranger filing the appeal would move someone else's case, block its
     * closure and put their name in the audit trail; the service refuses it
     * from the report's own reporter, never from a body field.
     */
    @PostMapping("/{reportId}/appeal")
    public ResponseEntity<ReportView> appeal(PrincipalContext principal,
            @PathVariable long reportId, @RequestBody DecisionRequest request) {
        reports.appeal(reportId, principal.subjectId(), request.detail());
        return ResponseEntity.ok(ReportView.of(require(reportId)));
    }

    /** Closes a case. Platform only, excluding the shop. */
    @PostMapping("/{reportId}/close")
    public ResponseEntity<ReportView> close(PrincipalContext principal,
            @PathVariable long reportId) {
        reports.close(reportId, actor(principal));
        return ResponseEntity.ok(ReportView.of(require(reportId)));
    }

    /**
     * The case's audit trail, oldest first.
     *
     * <p>Its reporter and platform operators only. It names every actor and
     * decision, including the reporter's own submit; it is the record an appeal
     * is argued from.
     */
    @GetMapping("/{reportId}/timeline")
    public ResponseEntity<List<AuditView>> timeline(PrincipalContext principal,
            @PathVariable long reportId) {
        return ResponseEntity.ok(reports.timeline(reportId, principal.subjectId(),
                        isOperator(principal)).stream()
                .map(AuditView::of).toList());
    }

    /**
     * The reported content an operator reviews before deciding. Platform
     * operators only; the reference is fixed on the report row.
     */
    @GetMapping("/{reportId}/evidence")
    public ResponseEntity<EvidenceView> evidence(PrincipalContext principal,
            @PathVariable long reportId) {
        if (!isOperator(principal)) {
            throw new com.frostloom.market.merchant.ForbiddenException(principal.subjectId()
                    + " is not a platform operator; only an operator may read report evidence");
        }
        Report report = require(reportId);
        EvidenceContent content = evidence.content(report.targetType(), report.targetId());
        if (content == null) {
            throw new NoSuchElementException("no evidence for report " + reportId);
        }
        return ResponseEntity.ok(new EvidenceView(reportId, report.targetType(), report.targetId(),
                report.evidenceRef(), content.content(), content.attributes()));
    }

    /** The acting identity, derived from the verified token. */
    private static Actor actor(PrincipalContext principal) {
        return new Actor(principal.subjectId(), isOperator(principal));
    }

    private static boolean isOperator(PrincipalContext principal) {
        return principal.roleSet().contains("platform-operator")
                || principal.roleSet().contains("admin");
    }

    private Report require(long reportId) {
        return reports.find(reportId)
                .orElseThrow(() -> new NoSuchElementException("no report " + reportId));
    }

    /**
     * A report. {@code subjectId} is accepted and ignored: the reporter is the
     * token.
     */
    public record SubmitRequest(String targetType, long targetId, long shopId, String reason,
            long contentVersion, String operationId, String subjectId) {
    }

    /** A decision's free-text detail: the reason for a rejection, the action taken. */
    public record DecisionRequest(String detail) {
    }

    /**
     * A report as its reporter and the platform see it.
     *
     * <p>{@code evidenceRef} is included: it is what the adjudicator judges, and
     * the reporter is entitled to know which version of their content is being
     * judged. The reporter's own subject id is not repeated — they know who they
     * are, and a queue listing would then name reporters to every operator.
     */
    public record ReportView(long reportId, String targetType, long targetId, long shopId,
            String reason, String evidenceRef, String status) {

        static ReportView of(Report report) {
            return new ReportView(report.id(), report.targetType(), report.targetId(),
                    report.shopId(), report.reason(), report.evidenceRef(), report.status());
        }
    }

    /** The captured content an operator reads to adjudicate a report. */
    public record EvidenceView(long reportId, String targetType, long targetId,
            String evidenceRef, String content, java.util.Map<String, Object> attributes) {
    }

    /** One audit entry. */
    public record AuditView(String actor, String action, String detail) {

        static AuditView of(AuditTrail.Entry entry) {
            return new AuditView(entry.actorSubjectId(), entry.action(), entry.detail());
        }
    }
}
