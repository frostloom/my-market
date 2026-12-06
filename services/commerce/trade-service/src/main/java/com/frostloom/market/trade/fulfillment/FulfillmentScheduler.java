package com.frostloom.market.trade.fulfillment;

import java.util.List;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Turns a paid checkout's fulfilment groups into durable task rows.
 *
 * <p>This runs inside the payment's transaction, so a payment that commits has
 * its tasks and a payment that rolls back has none. Scheduling is idempotent on
 * the order line: a re-applied payment must not create a second task for a line,
 * because a second task is a second grant.
 *
 * <p>An AI line is only schedulable when it carries a beneficiary workspace.
 * That value comes from Billing's confirmed relationship at confirm time, never
 * from a client field; without it the grant has no target, and guessing one
 * would credit the wrong tenant.
 */
public final class FulfillmentScheduler {

    private final JdbcTemplate jdbc;
    private final FulfillmentTaskRepository tasks;
    private final TransactionTemplate transaction;

    public FulfillmentScheduler(String url, String username, String password,
            FulfillmentTaskRepository tasks) {
        this(dataSource(url, username, password), tasks);
    }

    public FulfillmentScheduler(DataSource dataSource, FulfillmentTaskRepository tasks) {
        this.jdbc = new JdbcTemplate(dataSource);
        this.tasks = tasks;
        PlatformTransactionManager manager = new DataSourceTransactionManager(dataSource);
        this.transaction = new TransactionTemplate(manager);
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    /**
     * Schedules every unit of a paid checkout.
     *
     * <p>Returns how many units were scheduled or already present. A group whose
     * kind is unknown is refused rather than defaulted: a typo must not silently
     * become a shipment.
     */
    public int schedulePaidCheckout(long checkoutId) {
        return transaction.execute(status -> {
            List<Line> lines = jdbc.query(
                    "SELECT l.id, l.quantity, l.allocated_cents, l.entitlement_plan_ref,"
                            + " l.beneficiary_workspace_id, g.id AS group_id, g.kind"
                            + " FROM order_line l JOIN fulfillment_group_line gl ON gl.line_id = l.id"
                            + " JOIN fulfillment_group g ON g.id = gl.group_id"
                            + " WHERE l.checkout_id = ? ORDER BY l.id",
                    (rs, rowNum) -> new Line(rs.getLong("id"), rs.getLong("group_id"),
                            rs.getString("kind"), rs.getLong("quantity"), rs.getLong("allocated_cents"),
                            rs.getObject("beneficiary_workspace_id") == null ? 0L
                                    : rs.getLong("beneficiary_workspace_id"),
                            rs.getString("entitlement_plan_ref")),
                    checkoutId);
            int scheduled = 0;
            for (Line line : lines) {
                String kind = kindOf(line);
                if ("AI_CREDIT".equals(kind) || "SUBSCRIPTION".equals(kind)) {
                    if (line.beneficiaryWorkspaceId() <= 0) {
                        throw new IllegalStateException("line " + line.lineId()
                                + " has no beneficiary workspace; an AI grant needs a target tenant");
                    }
                }
                long planId = planIdOf(line);
                tasks.schedule(line.groupId(), checkoutId, line.lineId(), kind, line.quantity(),
                        "AI_CREDIT".equals(kind) ? line.allocatedCents() : 0L, planId,
                        line.beneficiaryWorkspaceId());
                scheduled++;
            }
            return scheduled;
        });
    }

    /**
     * The group's kind is the authority, not the line's plan reference.
     *
     * <p>A line in an AI group is a credit; a line with an entitlement plan in a
     * subscription group is a subscription. A line in a physical group is a
     * shipment no matter what else it carries.
     */
    private static String kindOf(Line line) {
        return switch (line.groupKind()) {
            case "PHYSICAL" -> "PHYSICAL";
            case "AI_CREDIT" -> "AI_CREDIT";
            case "SUBSCRIPTION" -> "SUBSCRIPTION";
            default -> throw new IllegalArgumentException("unknown fulfilment group kind: "
                    + line.groupKind());
        };
    }

    /**
     * The subscription plan is the line's entitlement reference, which must be a
     * numeric plan id for the subscription group.
     */
    private static long planIdOf(Line line) {
        if (!"SUBSCRIPTION".equals(line.groupKind())) {
            return 0L;
        }
        String ref = line.entitlementPlanRef();
        if (ref == null || ref.isBlank()) {
            throw new IllegalStateException("line " + line.lineId()
                    + " is a subscription with no plan reference");
        }
        return Long.parseLong(ref);
    }

    private record Line(long lineId, long groupId, String groupKind, long quantity,
            long allocatedCents, long beneficiaryWorkspaceId, String entitlementPlanRef) {
    }
}
