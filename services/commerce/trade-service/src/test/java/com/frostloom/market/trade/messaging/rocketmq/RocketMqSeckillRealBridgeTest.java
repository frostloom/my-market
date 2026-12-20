package com.frostloom.market.trade.messaging.rocketmq;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.MigrationSql;
import com.frostloom.market.trade.inventory.InventoryLedgerService;
import com.frostloom.market.trade.seckill.JdbcSeckillAllocationCatalog;
import com.frostloom.market.trade.seckill.JdbcSeckillOrderStore;
import com.frostloom.market.trade.seckill.SeckillOrderConsumer;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.Statement;
import java.time.Duration;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/** Real broker proof for prepare -> reservation -> campaign close. */
@Testcontainers
@EnabledIfEnvironmentVariable(named = "SECKILL_REAL_BROKER", matches = "1")
class RocketMqSeckillRealBridgeTest {

    private static final String TOPIC = "mall_seckill_orders_v2";
    private static final String VERIFY_GROUP = "trade_seckill_order_verify_v1";
    private static final String[] MIGRATIONS = {
        "db/migration/V1__inventory.sql",
        "db/migration/V6__seckill_reservation.sql",
        "db/migration/V8__inventory_movement.sql",
        "db/migration/V14__seckill_item_snapshot.sql",
        "db/migration/V15__seckill_payment_lifecycle.sql",
        "db/migration/V16__seckill_release_resellable.sql",
        "db/migration/V17__seckill_refund.sql",
        "db/migration/V18__seckill_refund_execution.sql",
    };

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    @Test
    void prepareReserveAndCloseRoundTripThroughTheBroker() throws Exception {
        String endpoint = required("SECKILL_REAL_BROKER_ENDPOINT");
        assertEquals("task9-020a775-r4-seckill",
                required("R4_VERIFICATION_OWNER"));
        assertEquals("my-market-r4-verify", required("R4_VERIFICATION_PROJECT"));

        applyMigrations();
        DriverManagerDataSource dataSource = new DriverManagerDataSource(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        JdbcTemplate jdbc = new JdbcTemplate(dataSource);
        InventoryLedgerService ledger = new InventoryLedgerService(dataSource);
        JdbcSeckillOrderStore orders = new JdbcSeckillOrderStore(dataSource);
        JdbcSeckillAllocationCatalog catalog =
                new JdbcSeckillAllocationCatalog(ledger, dataSource);
        SeckillOrderConsumer consumer = new SeckillOrderConsumer(orders, catalog);
        RocketMqEnvelopeCodec codec = new RocketMqEnvelopeCodec();
        RocketMqSeckillWorker worker = new RocketMqSeckillWorker(codec, consumer,
                (topic, messageId, eventId, sha, len, reason) -> {
                    throw new AssertionError("real bridge poisoned " + messageId + ": " + reason);
                }, TOPIC);
        SimpleConsumerMessageSource source = new SimpleConsumerMessageSource(
                endpoint, TOPIC, VERIFY_GROUP, Duration.ofSeconds(10), Duration.ofSeconds(30));
        LazyRocketMqClient producer = new LazyRocketMqClient(endpoint, TOPIC);

        long sku = 6911L;
        long activity = 8911L;
        long externalAllocation = 7911L;
        String voucher = "S20261213120000000001";
        ledger.stockIn(sku, 2, "real-bridge", "real-bridge-stock");
        try {
            send(producer, "prepare", promotionPrepare(externalAllocation, activity));
            receiveAndApply(source, codec, worker, "promotion.prepare:" + activity + ":1");
            long internal = catalog.resolve(activity, externalAllocation);
            assertTrue(internal > 0);
            assertEquals(activity, orders.findAllocation(internal).orElseThrow().activityId());
            assertEquals(0, orders.findAllocation(internal).orElseThrow().held());

            send(producer, "reserve", reservation(voucher, externalAllocation, activity));
            receiveAndApply(source, codec, worker,
                    "seckill.reservation:" + voucher);
            assertTrue(orders.findOrder(voucher).isPresent());
            assertEquals(1, orders.findAllocation(internal).orElseThrow().held());

            send(producer, "close", campaignEnd(externalAllocation, activity));
            receiveAndApply(source, codec, worker,
                    "seckill.campaign.end_requested:" + activity + ":1");
            assertEquals(1L, jdbc.queryForObject(
                    "SELECT returned FROM inventory_allocation WHERE id = ?",
                    Long.class, internal));
            assertEquals(1, jdbc.queryForObject(
                    "SELECT closed FROM inventory_allocation WHERE id = ?",
                    Integer.class, internal));
        } finally {
            source.close();
            producer.close();
            orders.close();
            ledger.close();
        }
    }

    private static void receiveAndApply(SimpleConsumerMessageSource source,
            RocketMqEnvelopeCodec codec, RocketMqSeckillWorker worker, String expected)
            throws Exception {
        long deadline = System.nanoTime() + Duration.ofSeconds(45).toNanos();
        while (System.nanoTime() < deadline) {
            SeckillMessageSource.Delivery delivery = source.receive();
            if (delivery == null) {
                continue;
            }
            String eventId = codec.decode(delivery.body()).eventId();
            if (!expected.equals(eventId)) {
                source.acknowledge(delivery);
                continue;
            }
            RocketMqSeckillWorker.Outcome outcome = worker.handle(
                    delivery.messageId(), delivery.body());
            assertEquals(RocketMqSeckillWorker.Outcome.APPLIED, outcome);
            source.acknowledge(delivery);
            return;
        }
        throw new AssertionError("broker event not observed: " + expected);
    }

    private static void send(LazyRocketMqClient producer, String eventId, String body)
            throws Exception {
        String receipt = producer.send("", eventId, eventId, body.getBytes());
        assertNotNull(receipt);
        assertTrue(!receipt.isBlank());
    }

    private static String promotionPrepare(long allocationId, long activityId) {
        return "{\"event_id\":\"promotion.prepare:" + activityId + ":1\","
                + "\"event_type\":\"promotion.prepare\",\"schema_version\":1,"
                + "\"aggregate_id\":\"" + activityId + "\",\"aggregate_version\":1,"
                + "\"occurred_at_ms\":1795771200123,"
                + "\"payload\":{\"schema_version\":1,\"activity_id\":" + activityId
                + ",\"goods_id\":6911,\"allocation_id\":" + allocationId
                + ",\"allocation_source\":\"finite_goods\",\"quantity\":2,"
                + "\"ordinary_price_cent\":200,\"seckill_price_cent\":100,"
                + "\"start_at_ms\":1795770000123,\"end_at_ms\":1795774800123,"
                + "\"effective_deadline_ms\":1795774800123,\"promotion_version\":1,"
                + "\"item_type\":1,\"face_cent\":0,\"bonus_cent\":0,"
                + "\"operator\":\"real-bridge\"}}";
    }

    private static String reservation(String voucher, long allocationId, long activityId) {
        String eventId = "seckill.reservation:" + voucher;
        return "{\"event_id\":\"" + eventId + "\","
                + "\"event_type\":\"seckill.reservation\",\"schema_version\":2,"
                + "\"aggregate_id\":\"" + voucher + "\",\"aggregate_version\":1,"
                + "\"occurred_at_ms\":1795771200123,"
                + "\"payload\":{\"voucher\":\"" + voucher + "\","
                + "\"activity_id\":" + activityId + ",\"tenant_id\":920701,"
                + "\"goods_id\":6911,\"price_cent\":100,\"face_cent\":0,\"bonus_cent\":0,"
                + "\"item_type\":1,\"created_ms\":1795771200123,"
                + "\"event_id\":\"" + eventId + "\",\"transport_version\":2,"
                + "\"policy_version\":2,\"ordinary_price_cent\":200,"
                + "\"discount_deadline_ms\":1795774800123,\"allocation_id\":"
                + allocationId + ",\"promotion_version\":1,"
                + "\"start_at_ms\":1795770000123,\"end_at_ms\":1795774800123}}";
    }

    private static String campaignEnd(long allocationId, long activityId) {
        return "{\"event_id\":\"seckill.campaign.end_requested:" + activityId + ":1\","
                + "\"event_type\":\"seckill.campaign.end_requested\",\"schema_version\":2,"
                + "\"aggregate_id\":\"" + activityId + "\",\"aggregate_version\":1,"
                + "\"occurred_at_ms\":1795774800123,"
                + "\"payload\":{\"activity_id\":" + activityId + ","
                + "\"allocation_id\":" + allocationId + ",\"promotion_version\":1}}";
    }

    private static void applyMigrations() throws Exception {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String migration : MIGRATIONS) {
                for (String sql : MigrationSql.statements(migration)) {
                    statement.execute(sql);
                }
            }
        }
    }

    private static String required(String name) {
        String value = System.getenv(name);
        if (value == null || value.isBlank()) {
            throw new IllegalStateException(name + " is required");
        }
        return value;
    }
}
