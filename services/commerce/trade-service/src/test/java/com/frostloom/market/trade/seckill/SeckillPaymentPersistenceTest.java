package com.frostloom.market.trade.seckill;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.inventory.InventoryLedgerService;
import io.grpc.stub.StreamObserver;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.sql.Timestamp;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.List;
import java.util.concurrent.atomic.AtomicReference;
import mall.v1.Order;
import mall.v1.Common;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.springframework.jdbc.core.JdbcTemplate;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The paid and unpaid ends of a seckill reservation against real MySQL.
 *
 * <p>A payment is not a second order: it settles the reservation, converts the
 * campaign hold into a sale, and creates exactly one durable fulfilment unit
 * in the same transaction. A timeout and a success race on the reservation row,
 * so only one can produce a terminal outcome.
 */
@Testcontainers
class SeckillPaymentPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static final long TENANT = 920701L;
    private static final long ACTIVITY = 9401L;
    private static final Clock CLOCK =
            Clock.fixed(Instant.parse("2026-12-12T04:15:00Z"), ZoneOffset.UTC);

    private static InventoryLedgerService ledger;
    private static JdbcSeckillOrderStore orders;
    private static SeckillOrderConsumer consumer;
    private static SeckillPaymentService payments;
    private static TradeSeckillGrpcService grpc;
    private static JdbcSeckillRefundStore refunds;
    private static JdbcTemplate jdbc;

    @BeforeAll
    static void setUp() throws Exception {
        apply("db/migration/V1__inventory.sql");
        apply("db/migration/V2__checkout_orders.sql");
        apply("db/migration/V3__payment_tasks.sql");
        apply("db/migration/V4__fulfillment.sql");
        apply("db/migration/V5__aftersale_refund.sql");
        apply("db/migration/V6__seckill_reservation.sql");
        apply("db/migration/V8__inventory_movement.sql");
        apply("db/migration/V11__fulfillment_lease.sql");
        apply("db/migration/V14__seckill_item_snapshot.sql");
        apply("db/migration/V15__seckill_payment_lifecycle.sql");
        apply("db/migration/V16__seckill_release_resellable.sql");
        apply("db/migration/V17__seckill_refund.sql");
        apply("db/migration/V18__seckill_refund_execution.sql");
        ledger = new InventoryLedgerService(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        orders = new JdbcSeckillOrderStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        consumer = new SeckillOrderConsumer(orders);
        payments = new SeckillPaymentService(orders, CLOCK);
        grpc = new TradeSeckillGrpcService(consumer, orders, payments, CLOCK);
        refunds = new JdbcSeckillRefundStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        jdbc = new JdbcTemplate(new org.springframework.jdbc.datasource.DriverManagerDataSource(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword()));
    }

    @AfterAll
    static void tearDown() {
        ledger.close();
        orders.close();
        refunds.close();
    }

    @Test
    void aRepeatedBeginReturnsOneStablePaymentAttempt() {
        SeededOrder order = createOrder("S20261212400000000001", 1, 1990, 0, 0, 1, 6401);

        SeckillPaymentStart first = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);
        SeckillPaymentStart replay = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);

        assertEquals(first.tradeNo(), replay.tradeNo());
        assertFalse(first.reused());
        assertTrue(replay.reused());
        assertEquals(1, count("SELECT COUNT(*) FROM seckill_payment_attempt WHERE order_id = ?",
                order.orderId()));
    }

    @Test
    void aPaymentCannotBeOpenedForAnotherTenant() {
        SeededOrder order = createOrder("S20261212400000000002", 1, 1990, 0, 0, 1, 6402);

        assertThrows(RuntimeException.class,
                () -> payments.beginPayment(order.reservationId(), TENANT + 1, "mock", 1990));
        assertEquals(0, count("SELECT COUNT(*) FROM seckill_payment_attempt WHERE order_id = ?",
                order.orderId()));
    }

    @Test
    void aSuccessfulPaymentMovesTheHoldToSoldAndSchedulesOneShipment() {
        SeededOrder order = createOrder("S20261212400000000003", 1, 1990, 0, 0, 1, 6403);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);

        SeckillPaymentResult settled = payments.handleCallback(TENANT, order.reservationId(), "mock",
                start.tradeNo(), 1990, true, true);
        SeckillPaymentResult replay = payments.handleCallback(TENANT, order.reservationId(), "mock",
                start.tradeNo(), 1990, true, true);

        assertEquals("paid", settled.orderStatus());
        assertEquals("paid", replay.orderStatus());
        assertEquals("PAID", scalar("SELECT status FROM seckill_reservation WHERE order_id = ?",
                order.orderId()));
        assertEquals(0, count("SELECT held FROM inventory_allocation WHERE id = ?",
                order.allocationId()));
        assertEquals(1, count("SELECT sold FROM inventory_allocation WHERE id = ?",
                order.allocationId()));
        assertEquals(1, count("SELECT sold FROM inventory_ledger WHERE sku_id = ?", order.skuId()));
        assertEquals(0, count("SELECT seckill_allocated FROM inventory_ledger WHERE sku_id = ?",
                order.skuId()));
        assertEquals(1, count("SELECT COUNT(*) FROM fulfillment_task WHERE order_id = ?",
                order.orderId()));
        assertEquals("PHYSICAL", scalar(
                "SELECT kind FROM fulfillment_task WHERE order_id = ?", order.orderId()));
    }

    @Test
    void aCreditPaymentSchedulesTheFrozenTenantAndAmount() {
        SeededOrder order = createOrder("S20261212400000000004", 1, 1990, 10_000, 500, 2, 6404);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);

        payments.handleCallback(TENANT, order.reservationId(), "mock", start.tradeNo(),
                1990, true, true);

        assertEquals("AI_CREDIT", scalar(
                "SELECT kind FROM fulfillment_task WHERE order_id = ?", order.orderId()));
        assertEquals(10_500L, count(
                "SELECT amount_cents FROM fulfillment_task WHERE order_id = ?", order.orderId()));
        assertEquals(TENANT, count(
                "SELECT tenant_id FROM fulfillment_task WHERE order_id = ?", order.orderId()));
    }

    @Test
    void aLatePaymentDoesNotFulfilAClosedReservation() {
        SeededOrder order = createOrder("S20261212400000000005", 1, 1990, 0, 0, 1, 6405);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);
        ageReservation(order.reservationId());
        assertTrue(orders.expireIfDue(order.reservationId(), Duration.ofMinutes(15)));

        SeckillPaymentResult late = payments.handleCallback(TENANT, order.reservationId(), "mock",
                start.tradeNo(), 1990, true, true);

        assertEquals("closed", late.orderStatus());
        assertEquals("pending", late.compensationStatus());
        assertEquals(0, count("SELECT COUNT(*) FROM fulfillment_task WHERE order_id = ?",
                order.orderId()));
        assertEquals(1, count(
                "SELECT COUNT(*) FROM outbox_event WHERE event_type = 'SECKILL_REFUND_REQUIRED'"
                        + " AND aggregate_id = ?", order.orderId()));
        assertEquals(1, count("SELECT returned FROM inventory_allocation WHERE id = ?",
                order.allocationId()));
    }

    @Test
    void theGoOrderServiceCanOpenPaySettleAndReadASeckillOrder() {
        SeededOrder order = createOrder("S20261212400000000006", 1, 1990, 0, 0, 1, 6406);

        Order.BeginPaymentReply begin = begin(order.reservationId());
        Order.OrderReply before = get(order.reservationId());
        Order.OrderReply paid = markPaid(order.reservationId(), begin.getTradeNo());
        Order.OrderReply read = get(order.reservationId());

        assertTrue(begin.getTradeNo().startsWith("SPAY-"));
        assertEquals("created", before.getStatus());
        assertEquals("paid", paid.getStatus());
        assertEquals("paid", read.getStatus());
        assertEquals(1990, read.getAmountCent());
        assertEquals(1, read.getItemsCount());
        assertEquals(order.skuId(), read.getItems(0).getGoodsId());
    }

    @Test
    void aFailureCallbackCannotDowngradeASettledPayment() {
        SeededOrder order = createOrder("S20261212400000000007", 1, 1990, 0, 0, 1, 6407);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);
        payments.handleCallback(TENANT, order.reservationId(), "mock", start.tradeNo(),
                1990, true, true);

        SeckillPaymentResult failure = payments.handleCallback(TENANT, order.reservationId(), "mock",
                start.tradeNo(), 1990, false, true);

        assertEquals("paid", failure.orderStatus());
        assertEquals("PAID", scalar("SELECT status FROM seckill_reservation WHERE order_id = ?",
                order.orderId()));
        assertEquals("SUCCEEDED", scalar(
                "SELECT status FROM seckill_payment_attempt WHERE order_id = ?", order.orderId()));
    }

    @Test
    void aCallbackForAnotherTenantCannotSettleTheReservation() {
        SeededOrder order = createOrder("S20261212400000000008", 1, 1990, 0, 0, 1, 6408);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);

        assertThrows(RuntimeException.class, () -> grpc.markPaid(Order.MarkPaidReq.newBuilder()
                        .setTenantId(TENANT + 1).setOrderNo(order.reservationId())
                        .setProvider("mock").setProviderTradeNo(start.tradeNo())
                        .setAmountCent(1990).setPaid(true).setSignatureVerified(true).build(),
                observer(ignored -> {
                })));

        assertEquals("PENDING_PAYMENT", scalar(
                "SELECT status FROM seckill_reservation WHERE order_id = ?", order.orderId()));
        assertEquals(0, count("SELECT COUNT(*) FROM fulfillment_task WHERE order_id = ?",
                order.orderId()));
    }

    @Test
    void theGoOrderServiceCancelsAnUnpaidReservationAndReturnsItsUnit() {
        SeededOrder order = createOrder("S20261212400000000009", 1, 1990, 0, 0, 1, 6409);

        Order.OrderReply cancelled = cancel(order.reservationId(), TENANT);

        assertEquals("closed", cancelled.getStatus());
        assertEquals("released", cancelled.getClosedReason());
        assertEquals("CLOSED", scalar(
                "SELECT status FROM seckill_reservation WHERE order_id = ?", order.orderId()));
        assertEquals(0, count("SELECT held FROM inventory_allocation WHERE id = ?",
                order.allocationId()));
        assertEquals(1, count("SELECT returned FROM inventory_allocation WHERE id = ?",
                order.allocationId()));
    }

    @Test
    void aPaidOrderCannotBeCancelled() {
        SeededOrder order = createOrder("S20261212400000000010", 1, 1990, 0, 0, 1, 6410);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);
        markPaid(order.reservationId(), start.tradeNo());

        assertThrows(RuntimeException.class, () -> cancel(order.reservationId(), TENANT));

        assertEquals("PAID", scalar(
                "SELECT status FROM seckill_reservation WHERE order_id = ?", order.orderId()));
        assertEquals(1, count("SELECT sold FROM inventory_allocation WHERE id = ?",
                order.allocationId()));
    }

    @Test
    void aDeliveredFulfillmentProjectsAsAFulfilledOrder() {
        SeededOrder order = createOrder("S20261212400000000011", 1, 1990, 0, 0, 1, 6411);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);
        markPaid(order.reservationId(), start.tradeNo());
        jdbc.update("UPDATE fulfillment_task SET state = 'DELIVERED' WHERE order_id = ?",
                order.orderId());

        Order.OrderReply read = get(order.reservationId());
        Order.SeckillOrderStateReply state = grpcState(order.reservationId());

        assertEquals("fulfilled", read.getStatus());
        assertFalse(read.getFulfilledAt().isBlank());
        assertEquals("fulfilled", state.getStatus());
    }

    @Test
    void refundingAnUnfulfilledPaidOrderCancelsItsTaskOnce() {
        SeededOrder order = createOrder("S20261212400000000012", 1, 1990, 0, 0, 1, 6412);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);
        markPaid(order.reservationId(), start.tradeNo());

        Order.RefundReply first = refund(order.reservationId(), TENANT);
        Order.RefundReply replay = refund(order.reservationId(), TENANT);

        assertEquals("refunding", first.getStatus());
        assertEquals(1990, first.getRefundCent());
        assertEquals("refunding", replay.getStatus());
        assertEquals("REFUNDING", scalar(
                "SELECT status FROM seckill_reservation WHERE order_id = ?", order.orderId()));
        assertEquals("CANCELLED", scalar(
                "SELECT state FROM fulfillment_task WHERE order_id = ?", order.orderId()));
        assertEquals(1, count("SELECT COUNT(*) FROM seckill_refund WHERE order_id = ?",
                order.orderId()));
        assertEquals(1, count("SELECT sold FROM inventory_allocation WHERE id = ?",
                order.allocationId()), "stock waits for channel success before returning");
        assertEquals(1, count("SELECT COUNT(*) FROM outbox_event"
                + " WHERE event_type = 'SECKILL_REFUND_REQUESTED' AND aggregate_id = ?",
                order.orderId()));
    }

    @Test
    void anExecutingFulfillmentCannotBeRefundedAutomatically() {
        SeededOrder order = createOrder("S20261212400000000013", 1, 1990, 0, 0, 1, 6413);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);
        markPaid(order.reservationId(), start.tradeNo());
        jdbc.update("UPDATE fulfillment_task SET state = 'EXECUTING' WHERE order_id = ?",
                order.orderId());

        assertThrows(RuntimeException.class, () -> refund(order.reservationId(), TENANT));

        assertEquals("PAID", scalar(
                "SELECT status FROM seckill_reservation WHERE order_id = ?", order.orderId()));
        assertEquals("EXECUTING", scalar(
                "SELECT state FROM fulfillment_task WHERE order_id = ?", order.orderId()));
        assertEquals(0, count("SELECT COUNT(*) FROM seckill_refund WHERE order_id = ?",
                order.orderId()));
    }

    @Test
    void aConfirmedRefundReturnsStockAndCannotBeReturnedAgain() {
        SeededOrder order = createOrder("S20261212400000000014", 1, 1990, 0, 0, 1, 6414);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);
        markPaid(order.reservationId(), start.tradeNo());
        refund(order.reservationId(), TENANT);
        makeRefundDue(order.orderId());
        SeckillRefundWorker worker = refundWorker(task -> task.amountCents());

        assertEquals(1, worker.runOnce(10));
        assertEquals(0, worker.runOnce(10), "a succeeded unit is never claimed again");

        assertEquals("SUCCEEDED", scalar(
                "SELECT status FROM seckill_refund WHERE order_id = ?", order.orderId()));
        assertEquals("REFUNDED", scalar(
                "SELECT status FROM seckill_reservation WHERE order_id = ?", order.orderId()));
        assertEquals(0, count("SELECT sold FROM inventory_allocation WHERE id = ?",
                order.allocationId()));
        assertEquals(1, count("SELECT refunded FROM inventory_allocation WHERE id = ?",
                order.allocationId()));
        assertEquals(0, ledger.sold(order.skuId()));
        assertEquals(1, ledger.available(order.skuId()));
        assertEquals(0, consumer.closeCampaign(order.allocationId(), ACTIVITY),
                "a refunded unit is not campaign remainder");
        assertEquals(1, ledger.available(order.skuId()), "campaign close cannot return it twice");
        assertEquals("refunded", refund(order.reservationId(), TENANT).getStatus());
    }

    @Test
    void anUnknownRefundOutcomeKeepsStockSoldForRetry() {
        SeededOrder order = createOrder("S20261212400000000015", 1, 1990, 0, 0, 1, 6415);
        SeckillPaymentStart start = payments.beginPayment(order.reservationId(), TENANT, "mock",
                1990);
        markPaid(order.reservationId(), start.tradeNo());
        refund(order.reservationId(), TENANT);
        makeRefundDue(order.orderId());
        SeckillRefundWorker worker = refundWorker(task -> {
            throw new IllegalStateException("provider timeout");
        });

        assertEquals(1, worker.runOnce(10));

        assertEquals("UNKNOWN", scalar(
                "SELECT status FROM seckill_refund WHERE order_id = ?", order.orderId()));
        assertEquals(1, count("SELECT attempts FROM seckill_refund WHERE order_id = ?",
                order.orderId()));
        assertEquals("REFUNDING", scalar(
                "SELECT status FROM seckill_reservation WHERE order_id = ?", order.orderId()));
        assertEquals(1, count("SELECT sold FROM inventory_allocation WHERE id = ?",
                order.allocationId()));
        assertEquals(0, ledger.available(order.skuId()));
    }

    @Test
    void seckillOrdersListByTenantWithStableCursorPagination() {
        long listTenant = TENANT + 44;
        SeededOrder oldest = createOrder("S20261212400000000016", 1, 1990, 0, 0, 1, 6416);
        SeededOrder middle = createOrder("S20261212400000000017", 1, 1990, 0, 0, 1, 6417);
        SeededOrder newest = createOrder("S20261212400000000018", 1, 1990, 0, 0, 1, 6418);
        jdbc.update("UPDATE seckill_reservation SET tenant_id = ? WHERE order_id IN (?, ?, ?)",
                listTenant, oldest.orderId(), middle.orderId(), newest.orderId());
        jdbc.update("UPDATE seckill_reservation SET created_at = '2026-12-12 04:00:00'"
                + " WHERE order_id = ?", oldest.orderId());
        jdbc.update("UPDATE seckill_reservation SET created_at = '2026-12-12 04:01:00'"
                + " WHERE order_id = ?", middle.orderId());
        jdbc.update("UPDATE seckill_reservation SET created_at = '2026-12-12 04:02:00'"
                + " WHERE order_id = ?", newest.orderId());

        Order.ListOrdersReply first = grpcList(listTenant, "", 2);
        Order.ListOrdersReply second = grpcList(listTenant, first.getNextCursor(), 2);
        Order.ListOrdersReply foreign = grpcList(listTenant + 1, "", 10);

        assertEquals(List.of(newest.reservationId(), middle.reservationId()),
                first.getItemsList().stream().map(Order.OrderReply::getOrderNo).toList());
        assertTrue(first.getHasMore());
        assertFalse(first.getNextCursor().isBlank());
        assertEquals(List.of(oldest.reservationId()),
                second.getItemsList().stream().map(Order.OrderReply::getOrderNo).toList());
        assertFalse(second.getHasMore());
        assertTrue(foreign.getItemsList().isEmpty());
    }

    private static SeededOrder createOrder(String reservation, long quantity, long price,
            long faceValue, long bonus, int itemType, long skuSuffix) {
        long sku = 7000L + skuSuffix;
        ledger.stockIn(sku, quantity, "seed", "seed-" + skuSuffix);
        long allocation = ledger.allocateToSeckill(sku, quantity, "campaign-" + skuSuffix,
                "alloc-" + skuSuffix);
        orders.setActivity(allocation, ACTIVITY);
        long orderId = consumer.createOrder(new SeckillReservationCommand(reservation, TENANT,
                allocation, new SeckillReservationSnapshot(ACTIVITY, sku, price, 2990,
                        faceValue, bonus, itemType, quantity,
                        Instant.parse("2026-12-12T03:00:00Z").toEpochMilli(),
                        Instant.parse("2026-12-12T05:00:00Z").toEpochMilli(),
                        Instant.parse("2026-12-12T04:00:00Z").toEpochMilli(), 3)));
        return new SeededOrder(orderId, reservation, allocation, sku);
    }

    private static void ageReservation(String reservation) {
        jdbc.update("UPDATE seckill_reservation"
                + " SET created_at = DATE_SUB(CURRENT_TIMESTAMP, INTERVAL 16 MINUTE)"
                + " WHERE reservation_id = ?", reservation);
    }

    private static void makeRefundDue(long orderId) {
        jdbc.update("UPDATE seckill_refund SET next_run_at = ? WHERE order_id = ?",
                Timestamp.from(CLOCK.instant().minusSeconds(1)), orderId);
    }

    private static SeckillRefundWorker refundWorker(SeckillRefundChannel channel) {
        return new SeckillRefundWorker(refunds, channel, "refund-test", Duration.ofSeconds(30),
                Duration.ofSeconds(5), 3, CLOCK);
    }

    private static Order.BeginPaymentReply begin(String reservationId) {
        AtomicReference<Order.BeginPaymentReply> reply = new AtomicReference<>();
        grpc.beginPayment(Order.BeginPaymentReq.newBuilder()
                        .setTenantId(TENANT).setOrderNo(reservationId)
                        .setProvider("mock").setAmountCent(1990).build(),
                observer(reply::set));
        return reply.get();
    }

    private static Order.OrderReply markPaid(String reservationId, String tradeNo) {
        AtomicReference<Order.OrderReply> reply = new AtomicReference<>();
        grpc.markPaid(Order.MarkPaidReq.newBuilder()
                        .setTenantId(TENANT).setOrderNo(reservationId)
                        .setProvider("mock").setProviderTradeNo(tradeNo)
                        .setAmountCent(1990).setPaid(true).setSignatureVerified(true).build(),
                observer(reply::set));
        return reply.get();
    }

    private static Order.OrderReply get(String reservationId) {
        AtomicReference<Order.OrderReply> reply = new AtomicReference<>();
        grpc.getOrder(Order.GetOrderReq.newBuilder()
                        .setTenantId(TENANT).setOrderNo(reservationId).build(),
                observer(reply::set));
        return reply.get();
    }

    private static Order.OrderReply cancel(String reservationId, long tenantId) {
        AtomicReference<Order.OrderReply> reply = new AtomicReference<>();
        grpc.cancelOrder(Order.CancelOrderReq.newBuilder()
                        .setTenantId(tenantId).setOrderNo(reservationId).build(),
                observer(reply::set));
        return reply.get();
    }

    private static Order.RefundReply refund(String reservationId, long tenantId) {
        AtomicReference<Order.RefundReply> reply = new AtomicReference<>();
        grpc.refundOrder(Order.RefundOrderReq.newBuilder()
                        .setTenantId(tenantId).setOrderNo(reservationId).build(),
                observer(reply::set));
        return reply.get();
    }

    private static Order.SeckillOrderStateReply grpcState(String reservationId) {
        AtomicReference<Order.SeckillOrderStateReply> reply = new AtomicReference<>();
        grpc.getSeckillOrderState(Order.GetSeckillOrderStateReq.newBuilder()
                        .setOrderNo(reservationId).build(),
                observer(reply::set));
        return reply.get();
    }

    private static Order.ListOrdersReply grpcList(long tenantId, String cursor, int pageSize) {
        AtomicReference<Order.ListOrdersReply> reply = new AtomicReference<>();
        grpc.listOrders(Order.ListOrdersReq.newBuilder()
                        .setTenantId(tenantId)
                        .setPage(Common.PageReq.newBuilder()
                                .setCursor(cursor).setPageSize(pageSize))
                        .build(),
                observer(reply::set));
        return reply.get();
    }

    private static <T> StreamObserver<T> observer(java.util.function.Consumer<T> onNext) {
        return new StreamObserver<>() {
            @Override
            public void onNext(T value) {
                onNext.accept(value);
            }

            @Override
            public void onError(Throwable failure) {
                throw failure instanceof RuntimeException runtime
                        ? runtime : io.grpc.Status.fromThrowable(failure).asRuntimeException();
            }

            @Override
            public void onCompleted() {
            }
        };
    }

    private static long count(String sql, Object... args) {
        Long value = jdbc.queryForObject(sql, Long.class, args);
        return value == null ? 0 : value;
    }

    private static String scalar(String sql, Object... args) {
        return jdbc.queryForObject(sql, String.class, args);
    }

    private static void apply(String resource) throws IOException, SQLException {
        String sql;
        try (InputStream in = SeckillPaymentPersistenceTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            assertTrue(in != null, resource + " must be on the test classpath");
            sql = new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String part : SeckillPersistenceTest.splitStatements(sql)) {
                statement.execute(part);
            }
        }
    }

    private record SeededOrder(long orderId, String reservationId, long allocationId, long skuId) {
    }
}
