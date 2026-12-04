package bench;

import bench.v1.GetOrderRequest;
import bench.v1.OrderReply;
import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;

/**
 * The order_query scenario: one point read by order number, tenant-scoped, with
 * no write path.
 *
 * <p>The schema is a separate field rather than part of the DSN so the service
 * can assert it carries the benchmark prefix before issuing a query.
 */
public final class OrderQueryService {

    private final Connection conn;
    private final String schema;

    public OrderQueryService(Connection conn, String schema) {
        this.conn = conn;
        this.schema = schema;
    }

    /**
     * Returns one order only when it belongs to the requesting tenant. A
     * cross-tenant read is not-found, never another tenant's row.
     */
    public OrderReply getOrder(GetOrderRequest req) throws Exception {
        if (req.getOrderNo().isEmpty() || req.getTenantId() == 0) {
            throw new IllegalArgumentException("orderquery: order_no and tenant_id required");
        }
        String query = "SELECT order_no, tenant_id, status, amount_cent, created_at_ms FROM `"
                + schema + "`.bench_orders WHERE order_no = ? AND tenant_id = ?";
        try (PreparedStatement ps = conn.prepareStatement(query)) {
            ps.setString(1, req.getOrderNo());
            ps.setLong(2, req.getTenantId());
            try (ResultSet rs = ps.executeQuery()) {
                if (!rs.next()) {
                    throw new SQLException("orderquery: order not found");
                }
                return OrderReply.newBuilder()
                        .setOrderNo(rs.getString("order_no"))
                        .setTenantId(rs.getLong("tenant_id"))
                        .setStatus(rs.getString("status"))
                        .setAmountCent(rs.getLong("amount_cent"))
                        .setCreatedAtMs(rs.getLong("created_at_ms"))
                        .build();
            }
        }
    }
}
