package com.frostloom.market.edge.governance;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.governance.EvidenceStore;
import com.frostloom.market.governance.JdbcReportStore;
import com.frostloom.market.governance.ReportRepository;
import com.frostloom.market.governance.ReportService;
import com.frostloom.market.merchant.ShopMembershipRepository;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnBean;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Wires report adjudication into the Edge context.
 *
 * <p>Reports live in the edge because their target is a review or a message,
 * both of which the edge's schema owns. Trade never sees a report: it holds the
 * delivered-line fact reviews are keyed by, not the content a report is filed
 * against.
 *
 * <p>The audit trail is the same governance store the reviews and messaging
 * write to — one append-only table, so a report's timeline and a review's
 * moderation entries are the same record read two ways.
 *
 * <p>Every bean is conditional on a datasource. Without a database the process
 * still boots, readiness reports the missing key, and the report routes are
 * simply absent rather than failing on the first request.
 */
@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class GovernanceConfiguration {

    /**
     * The report store: cases and the audit trail, one connection.
     *
     * <p>One store rather than two because both write {@code governance_*}, and
     * a second connection would let the case row and its audit entry commit
     * separately — the case would exist with no record of who opened it.
     *
     * <p>Not annotated {@code @ConditionalOnBean(DataSource.class)}: the class
     * already requires the datasource property, and a conditional on a bean
     * another configuration class defines depends on the order those classes
     * happen to be processed. Injecting it directly resolves at instantiation,
     * when the definition exists either way.
     */
    @Bean
    public JdbcReportStore reportStore(DataSource dataSource) {
        return new JdbcReportStore(dataSource);
    }

    /**
     * The evidence capture.
     *
     * <p>Reads the review and message rows to prove the version the reporter
     * named is the stored one, then records a reference the adjudicator can
     * follow. It is separate from the report store because it is a read of
     * content, not a write of governance.
     */
    @Bean
    public JdbcEvidenceStore evidenceStore(DataSource dataSource) {
        return new JdbcEvidenceStore(dataSource);
    }

    /**
     * Report adjudication.
     *
     * <p>Declared on the ports, not the JDBC adapters, so a test can supply its
     * own. The parameter names match the bean names Spring falls back to when a
     * type has more than one candidate — the store bean also implements
     * {@code ReportRepository} and {@code AuditTrail}, and without the names a
     * second candidate would make the injection ambiguous.
     *
     * <p>The membership repository is what excludes an operator who belongs to
     * the reported shop: the platform flag alone is not enough, because that
     * operator would be judging a case about their own shop.
     */
    @Bean
    public ReportService reportService(ReportRepository reports, EvidenceStore evidence,
            AuditTrail audit, ShopMembershipRepository memberships) {
        return new ReportService(reports, evidence, memberships, audit);
    }
}
