package com.frostloom.market.trade.seckill;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.MigrationSql;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.PreparedStatement;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.List;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The operator's seckill reads against a real MySQL.
 *
 * <p>The service tests pin the rules; this pins the SQL. The reconciliation
 * {@code quantity = held + returned + sellable} is computed by the database, and
 * a subquery that counted the wrong rows would silently disagree with the
 * allocation the consumer's conditional update is actually checking.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class SeckillOperationsPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcSeckillOperations operations;

    @BeforeAll
    static void migrate() throws Exception {
        for (String file : List.of(
                "db/migration/V1__inventory.sql",
                "db/migration/V2__checkout_orders.sql",
                "db/migration/V3__payment_tasks.sql",
                "db/migration/V4__fulfillment.sql",
                "db/migration/V6__seckill_reservation.sql",
                "db/migration/V11__fulfillment_lease.sql",
                "db/migration/V14__seckill_item_snapshot.sql",
                "db/migration/V15__seckill_payment_lifecycle.sql",
                "db/migration/V16__seckill_release_resellable.sql",
                "db/migration/V17__seckill_refund.sql",
                "db/migration/V18__seckill_refund_execution.sql")) {
            try (Connection connection = open(); Statement statement = connection.createStatement()) {
                for (String sql : MigrationSql.statements(file)) {
                    statement.execute(sql);
                }
            }
        }
        operations = new JdbcSeckillOperations(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    /**
     * Fails if the reconciliation does not hold. The counters are what an
     * operator checks a campaign against; a sellable figure computed from the
     * wrong columns would make a stuck campaign look healthy.
     */
    @Test
    void anAllocationReconciles() throws SQLException {
        long allocation = allocation(9101L, 10L, 2L, 1L);

        SeckillOperationsRepository.Campaign campaign = operations.campaigns(null, 100).stream()
                .filter(c -> c.allocationId() == allocation).findFirst().orElseThrow();

        assertEquals(10L, campaign.quantity());
        assertEquals(2L, campaign.held());
        assertEquals(1L, campaign.returned());
        assertEquals(8L, campaign.sellable(), "quantity - held - sold");
        assertEquals(9101L, campaign.activityId());
        assertEquals(2L, campaign.reservationCount());
        assertEquals(1L, campaign.releasedCount());
    }

    /**
     * Fails if an allocation with no reservations is dropped. A campaign that
     * has not sold anything is exactly the one an operator needs to see before
     * it ends.
     */
    @Test
    void anAllocationWithNoReservationsStillAppears() throws SQLException {
        long allocation = allocation(9102L, 5L, 0L, 0L);

        SeckillOperationsRepository.Campaign campaign = operations.campaigns(9102L, 100).stream()
                .filter(c -> c.allocationId() == allocation).findFirst().orElseThrow();

        assertEquals(0L, campaign.reservationCount());
        assertEquals(5L, campaign.sellable());
    }

    /** Fails if the activity filter is not applied by the database. */
    @Test
    void theActivityFilterNarrowsTheCampaigns() throws SQLException {
        long mine = allocation(9103L, 5L, 0L, 0L);
        allocation(9104L, 5L, 0L, 0L);

        List<Long> ids = operations.campaigns(9103L, 100).stream()
                .map(SeckillOperationsRepository.Campaign::allocationId).toList();

        assertTrue(ids.contains(mine));
        assertTrue(operations.campaigns(9103L, 100).stream()
                .allMatch(c -> c.activityId() == 9103L));
    }

    /**
     * Fails if an allocation with no campaign is listed. Go has not bound it to
     * an activity, so it is not a campaign an operator can act on.
     */
    @Test
    void anUnboundAllocationIsNotACampaign() throws SQLException {
        long allocation = allocation(null, 5L, 0L, 0L);

        assertTrue(operations.campaigns(null, 500).stream()
                .noneMatch(c -> c.allocationId() == allocation));
    }

    /** Fails if a reservation is not scoped to its allocation. */
    @Test
    void reservationsAreScopedToTheAllocation() throws SQLException {
        long mine = allocation(9105L, 5L, 1L, 0L);
        long other = allocation(9105L, 5L, 1L, 0L);

        List<String> ids = operations.reservations(mine, 100).stream()
                .map(SeckillOperationsRepository.Reservation::reservationId).toList();

        assertEquals(1, ids.size());
        assertTrue(ids.get(0).startsWith("R" + mine));
        assertEquals(1, operations.reservations(other, 100).size());
    }

    /** Fails if the poison log is not readable at all, or loses its reason. */
    @Test
    void thePoisonLogIsReadable() throws SQLException {
        try (Connection connection = open();
                PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO inbox_failure (topic, message_id, event_id, payload_sha,"
                                + " payload_len, reason) VALUES ('mall_seckill_orders_v2', ?,"
                                + " 'V9', 'abc123', 42, 'allocation was never issued')")) {
            insert.setString(1, "msg-poison-" + System.nanoTime());
            insert.executeUpdate();
        }

        List<SeckillOperationsRepository.PoisonMessage> poison = operations.poison(100);

        assertTrue(poison.stream().anyMatch(p -> p.reason().equals("allocation was never issued")));
        assertTrue(poison.stream().allMatch(p -> p.topic().equals("mall_seckill_orders_v2")));
    }

    // ---- helpers ----

    /**
     * Seeds an allocation and its reservations.
     *
     * <p>Inserted directly rather than through the ledger: this test is about
     * the read, and going through the ledger would make every assertion depend
     * on the reserve path as well.
     */
    private static long allocation(Long activityId, long quantity, long held, long returned)
            throws SQLException {
        long sku = 7000L + System.nanoTime() % 100000;
        try (Connection connection = open();
                PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO inventory_allocation (sku_id, quantity, returned, held,"
                                + " activity_id, campaign_ref, idem_key)"
                                + " VALUES (?, ?, ?, ?, ?, 'campaign-test', ?)",
                        Statement.RETURN_GENERATED_KEYS)) {
            insert.setLong(1, sku);
            insert.setLong(2, quantity);
            insert.setLong(3, returned);
            insert.setLong(4, held);
            if (activityId == null) {
                insert.setNull(5, java.sql.Types.BIGINT);
            } else {
                insert.setLong(5, activityId);
            }
            insert.setString(6, "alloc-" + sku + "-" + System.nanoTime());
            insert.executeUpdate();
            long allocationId;
            try (var keys = insert.getGeneratedKeys()) {
                keys.next();
                allocationId = keys.getLong(1);
            }
            for (long i = 0; i < held; i++) {
                reservation(connection, allocationId, activityId, sku, i == 0);
            }
            return allocationId;
        }
    }

    private static void reservation(Connection connection, long allocationId, Long activityId,
            long sku, boolean released) throws SQLException {
        try (PreparedStatement insert = connection.prepareStatement(
                "INSERT INTO seckill_reservation (reservation_id, allocation_id, activity_id,"
                        + " sku_id, quantity, seckill_price_cent, ordinary_price_cent,"
                        + " promotion_version, accepted_at_ms, released, released_at)"
                        + " VALUES (?, ?, ?, ?, 1, 1990, 2990, 3, ?, ?, ?)")) {
            String reservationId = "R" + allocationId + "-" + System.nanoTime();
            insert.setString(1, reservationId);
            insert.setLong(2, allocationId);
            insert.setLong(3, activityId == null ? 0 : activityId);
            insert.setLong(4, sku);
            insert.setLong(5, 1765000000000L);
            insert.setBoolean(6, released);
            if (released) {
                insert.setTimestamp(7, new java.sql.Timestamp(1765000100000L));
            } else {
                insert.setNull(7, java.sql.Types.TIMESTAMP);
            }
            insert.executeUpdate();
        }
    }

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }
}
