package com.frostloom.market.trade.seckill;

import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Timestamp;
import java.time.Instant;
import java.util.List;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

/**
 * The operator's seckill reads, against Trade's own tables.
 *
 * <p>Every number on the screen is computed by the database, not by a client:
 * {@code sellable} is {@code quantity - held - sold}, and the reservation
 * counts are aggregates. A screen that summed its own pages would disagree with
 * the allocation row the consumer's conditional update is actually checking.
 */
public final class JdbcSeckillOperations implements SeckillOperationsRepository, AutoCloseable {

    private final JdbcTemplate jdbc;

    public JdbcSeckillOperations(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
    }

    public JdbcSeckillOperations(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    private static DataSource dataSource(String url, String username, String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
    }

    @Override
    public void close() {
        // JdbcTemplate holds no connection of its own.
    }

    /**
     * Allocations with their live and returned counts.
     *
     * <p>The reservation counts are a subquery per allocation rather than a join
     * with a GROUP BY: an allocation with no reservations must still appear, and
     * a left join would need a COALESCE the reader has to decode.
     */
    @Override
    public List<Campaign> campaigns(Long activityId, int limit) {
        String columns = "a.id, a.sku_id, a.activity_id, a.campaign_ref, a.quantity, a.held,"
                + " a.returned, a.quantity - a.held - a.sold - a.refunded AS sellable,"
                + " (SELECT COUNT(*) FROM seckill_reservation r WHERE r.allocation_id = a.id)"
                + "   AS reservation_count,"
                + " (SELECT COUNT(*) FROM seckill_reservation r"
                + "   WHERE r.allocation_id = a.id AND r.released = 1) AS released_count";
        if (activityId == null) {
            return jdbc.query("SELECT " + columns + " FROM inventory_allocation a"
                    + " WHERE a.activity_id IS NOT NULL ORDER BY a.id LIMIT ?",
                    JdbcSeckillOperations::mapCampaign, limit);
        }
        return jdbc.query("SELECT " + columns + " FROM inventory_allocation a"
                + " WHERE a.activity_id = ? ORDER BY a.id LIMIT ?",
                JdbcSeckillOperations::mapCampaign, activityId, limit);
    }

    @Override
    public List<Reservation> reservations(long allocationId, int limit) {
        return jdbc.query(
                "SELECT order_id, reservation_id, allocation_id, activity_id, sku_id, quantity,"
                        + " seckill_price_cent, ordinary_price_cent, released, accepted_at_ms,"
                        + " released_at FROM seckill_reservation WHERE allocation_id = ?"
                        + " ORDER BY order_id DESC LIMIT ?",
                JdbcSeckillOperations::mapReservation, allocationId, limit);
    }

    @Override
    public List<PoisonMessage> poison(int limit) {
        return jdbc.query(
                "SELECT id, topic, message_id, event_id, payload_sha, payload_len, reason, created_at"
                        + " FROM inbox_failure ORDER BY id DESC LIMIT ?",
                (rs, rowNum) -> new PoisonMessage(rs.getLong("id"), rs.getString("topic"),
                        rs.getString("message_id"), rs.getString("event_id"),
                        rs.getString("payload_sha"), rs.getInt("payload_len"),
                        rs.getString("reason"), instant(rs, "created_at")),
                limit);
    }

    private static Campaign mapCampaign(ResultSet rs, int rowNum) throws SQLException {
        // Read the nullable column before any other getLong: wasNull() describes
        // the most recent read, and an intervening one would silently clear it.
        Long activityId = rs.getObject("activity_id") == null ? null : rs.getLong("activity_id");
        return new Campaign(rs.getLong("id"), rs.getLong("sku_id"), activityId,
                rs.getString("campaign_ref"), rs.getLong("quantity"), rs.getLong("held"),
                rs.getLong("returned"), rs.getLong("sellable"),
                rs.getLong("reservation_count"), rs.getLong("released_count"));
    }

    private static Reservation mapReservation(ResultSet rs, int rowNum) throws SQLException {
        return new Reservation(rs.getLong("order_id"), rs.getString("reservation_id"),
                rs.getLong("allocation_id"), rs.getLong("activity_id"), rs.getLong("sku_id"),
                rs.getLong("quantity"), rs.getLong("seckill_price_cent"),
                rs.getLong("ordinary_price_cent"), rs.getBoolean("released"),
                Instant.ofEpochMilli(rs.getLong("accepted_at_ms")), instant(rs, "released_at"));
    }

    private static Instant instant(ResultSet rs, String column) throws SQLException {
        Timestamp value = rs.getTimestamp(column);
        return value == null ? null : value.toInstant();
    }
}
