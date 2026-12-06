package com.frostloom.market.trade.payment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.catalog.Money;
import com.frostloom.market.trade.MigrationSql;
import com.frostloom.market.trade.inventory.OptimisticLockException;
import com.frostloom.market.trade.messaging.outbox.EventSender;
import com.frostloom.market.trade.messaging.outbox.JdbcInboxDeduplicator;
import com.frostloom.market.trade.messaging.outbox.OutboxRelay;
import com.frostloom.market.trade.messaging.outbox.OutboxPublisher;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.Callable;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Payment, the outbox and deadlines against a real MySQL.
 *
 * <p>The in-memory tests pin the rules; these prove the rules survive two
 * connections. A conditional update that the database does not actually
 * serialise is not concurrency control, and an outbox id that the unique index
 * does not enforce is not deduplication.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class PaymentPersistenceTest {

    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-12-06T10:00:00Z"), ZoneOffset.UTC);
    private static final long PAYABLE = 6279L;
    private static final long QUOTE_VERSION = 3L;

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcPaymentStore store;
    private static PaymentService service;

    @BeforeAll
    static void setUp() throws Exception {
        applyMigration("db/migration/V1__inventory.sql");
        applyMigration("db/migration/V2__checkout_orders.sql");
        applyMigration("db/migration/V3__payment_tasks.sql");
        applyMigration("db/migration/V10__checkout_reservation.sql");
        store = new JdbcPaymentStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        service = new PaymentService(store, store, store, store, store::inTransaction, CLOCK);
    }

    @AfterAll
    static void tearDown() {
        store.close();
    }

    private long checkoutId;
    private String subject;

    @BeforeEach
    void seedCheckout() {
        // Each test gets its own checkout and buyer. The shared container and
        // the idempotency keys would otherwise let one test replay another's
        // payment attempt, which is exactly what these tests must not do.
        subject = "subject-" + System.nanoTime();
        store.insertCheckout(subject, PAYABLE, QUOTE_VERSION);
        checkoutId = store.lastCheckoutId();
    }

    /**
     * Fails if settlement is not conditional. Two callbacks arrive at once; a
     * read-then-write implementation lets both see PENDING and both settle.
     */
    @Test
    void concurrentDuplicateCallbacksSettleOnce() throws Exception {
        long tradeId = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");

        int callbacks = 8;
        ExecutorService pool = Executors.newFixedThreadPool(callbacks);
        CountDownLatch start = new CountDownLatch(1);
        AtomicInteger refused = new AtomicInteger();
        List<Future<?>> futures = new ArrayList<>();
        try {
            for (int i = 0; i < callbacks; i++) {
                futures.add(pool.submit((Callable<Void>) () -> {
                    start.await();
                    try {
                        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");
                    } catch (RuntimeException conflict) {
                        // A lost optimistic race is a refusal, not a second charge.
                        refused.incrementAndGet();
                    }
                    return null;
                }));
            }
            start.countDown();
            for (Future<?> future : futures) {
                future.get(30, TimeUnit.SECONDS);
            }
        } finally {
            pool.shutdownNow();
        }

        assertEquals(1, store.countSettled(tradeId), "eight concurrent callbacks must settle exactly once");
        assertEquals(1, store.countByAggregate(tradeId),
                "the fulfilment task must be enqueued exactly once");
        assertEquals("PAID", store.checkoutStatus(checkoutId));
    }

    /**
     * Fails if a paid order leaves its stock merely reserved. The units must
     * move from {@code order_reserved} to {@code sold}: a reservation that is
     * never committed removes the stock from sale forever, and every order
     * would slowly make the SKU unsellable.
     */
    @Test
    void aSettledOrderSellsItsReservedStock() {
        long sku = seedReservedCheckout(3, 1);
        long tradeId = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION,
                "pay-1");

        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");

        assertEquals(0L, store.ledgerColumn(sku, "order_reserved"),
                "the hold must be released into sold");
        assertEquals(1L, store.ledgerColumn(sku, "sold"));
        assertEquals("COMMITTED", store.reservationStatus(checkoutId));
    }

    /**
     * Fails if a closed order keeps its stock. The buyer never paid, so the
     * units must go back to available; a hold that outlives the order is a sale
     * that never happened.
     */
    @Test
    void aClosedOrderReturnsItsReservedStock() {
        long sku = seedReservedCheckout(3, 2);
        long tradeId = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION,
                "pay-1");

        service.processDeadline(store.deadlineFor(checkoutId), 1L);

        assertEquals("CLOSED", store.checkoutStatus(checkoutId));
        assertEquals(0L, store.ledgerColumn(sku, "order_reserved"));
        assertEquals(3L, store.ledgerColumn(sku, "ordinary_available"),
                "the two held units are back on sale");
        assertEquals("RELEASED", store.reservationStatus(checkoutId));
    }

    /**
     * Fails if the outbox is not durable. The event is written in the same
     * transaction as the settlement, so a crash after commit still has it.
     */
    @Test
    void settlementAndItsEventCommitTogether() {
        long tradeId = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");

        assertEquals("SUCCEEDED", store.attemptStatus(tradeId));
        assertEquals(1, store.countByAggregate(tradeId));
        assertEquals(OutboxPublisher.eventId("FULFILLMENT_DUE", "trade:" + tradeId),
                store.firstEventId(tradeId));
    }

    /**
     * Fails if a re-enqueued logical event creates a second row. The unique
     * index on the stable id is what makes a retried send safe.
     */
    @Test
    void reEnqueueingTheSameEventDoesNotDuplicateIt() {
        long tradeId = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");
        store.enqueue(OutboxPublisher.fulfilmentDue(tradeId));
        store.enqueue(OutboxPublisher.fulfilmentDue(tradeId));

        assertEquals(1, store.countByAggregate(tradeId));
    }

    /**
     * Fails if beginPayment is not idempotent in the database. A replayed pay
     * command must find the stored attempt rather than insert a second.
     */
    @Test
    void replayedBeginPaymentReturnsTheStoredAttempt() {
        long first = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "same");
        long second = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "same");

        assertEquals(first, second);
        assertEquals(1, store.countAttempts(checkoutId));
    }

    /**
     * Fails if a deadline closes a paid order. The row's status is the
     * authority; the wake-up is not.
     */
    @Test
    void aPaidOrderIsNotClosedByItsDeadline() {
        long tradeId = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");
        long taskId = store.deadlineFor(checkoutId);

        service.processDeadline(taskId, 1L);

        assertEquals("PAID", store.checkoutStatus(checkoutId));
        assertEquals("DONE", store.deadlineStatus(taskId));
    }

    /**
     * Fails if a stale lease can act. The generation check is a conditional
     * update in the database, so two workers waking after a crash cannot both
     * close.
     */
    @Test
    void aSupersededLeaseCannotCloseTheOrder() {
        service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        long taskId = store.deadlineFor(checkoutId);
        store.bumpGeneration(taskId);

        assertThrows(StaleLeaseException.class, () -> service.processDeadline(taskId, 1L));
        assertEquals("PENDING_PAYMENT", store.checkoutStatus(checkoutId));
    }

    /**
     * Fails if a late success is dropped or resurrects the order. The attempt
     * succeeded, the order stays closed, and a refund intent exists exactly
     * once.
     */
    @Test
    void aLateSuccessIsRecordedAndRefundedOnce() {
        long tradeId = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        long taskId = store.deadlineFor(checkoutId);
        service.processDeadline(taskId, 1L);
        assertEquals("CLOSED", store.checkoutStatus(checkoutId));

        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");
        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");

        assertEquals("SUCCEEDED", store.attemptStatus(tradeId));
        assertEquals(1, store.countByTypeFor(tradeId, "REFUND_REQUIRED"));
        assertEquals(0, store.countByTypeFor(tradeId, "FULFILLMENT_DUE"));
        assertEquals("CLOSED", store.checkoutStatus(checkoutId));
    }

    /**
     * Fails if a poison deadline is retried without bound. Its attempts are
     * recorded, it ends FAILED, and the order is untouched.
     */
    @Test
    void aPoisonDeadlineIsIsolated() {
        service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        long taskId = store.deadlineFor(checkoutId);
        store.poison(taskId);

        for (int attempt = 0; attempt < PaymentService.MAX_DEADLINE_ATTEMPTS; attempt++) {
            assertThrows(IllegalStateException.class, () -> service.processDeadline(taskId, 1L));
        }

        assertEquals("FAILED", store.deadlineStatus(taskId));
        assertEquals(PaymentService.MAX_DEADLINE_ATTEMPTS, store.deadlineAttempts(taskId));
        assertEquals("PENDING_PAYMENT", store.checkoutStatus(checkoutId));
    }

    /**
     * Fails if a deadline write is not conditional on the lease. A worker that
     * read generation 1 and writes after another worker moved to generation 2
     * must be refused, not overwrite the live worker's result.
     */
    @Test
    void aSaveFromASupersededLeaseIsRefused() {
        service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        long taskId = store.deadlineFor(checkoutId);
        DeadlineTaskRepository.Task stale = store.findTask(taskId).orElseThrow();
        store.bumpGeneration(taskId);

        assertThrows(StaleLeaseException.class,
                () -> store.save(stale.withStatus("DONE", stale.attempts())),
                "a superseded lease must not write");
        assertEquals("PENDING", store.deadlineStatus(taskId), "the live worker's row is untouched");
    }

    /**
     * Fails if a closed checkout can be marked paid. The status condition is
     * what stops a late success resurrecting an order the deadline closed.
     */
    @Test
    void aClosedCheckoutCannotBeMarkedPaid() {
        service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        long taskId = store.deadlineFor(checkoutId);
        service.processDeadline(taskId, 1L);
        assertEquals("CLOSED", store.checkoutStatus(checkoutId));

        assertThrows(IllegalStateException.class, () -> store.markPaid(checkoutId));
        assertEquals("CLOSED", store.checkoutStatus(checkoutId));
    }

    /**
     * Fails if a settlement write is unconditional. Two workers can hold the
     * same attempt; the one whose read is stale must be refused rather than
     * overwrite the version the other already advanced.
     */
    @Test
    void aStaleAttemptWriteIsRefused() {
        long tradeId = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        PaymentAttempt stale = store.findAttempt(tradeId).orElseThrow();
        PaymentAttempt settled = stale.withStatus("SUCCEEDED");
        store.save(settled, subject, null);

        assertThrows(OptimisticLockException.class, () -> store.save(settled, subject, null),
                "a second write at the same version must be refused");
        assertEquals(1, store.attemptVersion(tradeId));
    }

    /**
     * Fails if a failed send is recorded as delivered. The relay's rule is that
     * only an acknowledgement retires a row; against real MySQL that must mean
     * the row is still PENDING after an ambiguous send and SENT after a good
     * one, with the same id both times.
     */
    @Test
    void anAmbiguousSendKeepsTheRowPendingAndAcknowledgedSendRetiresIt() {
        long tradeId = service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");
        service.handleCallback("alipay", tradeId, new Money(PAYABLE), "SUCCESS");

        // Other tests share this container, so each assertion is about this
        // test's own row: the sweep's counts are covered by the in-memory test.
        OutboxRelay relay = new OutboxRelay(store, event -> {
            throw new EventSender.SendUnknownException("timeout", null);
        });
        relay.sweep(100);
        assertEquals("PENDING", store.outboxStatus(tradeId),
                "an ambiguous send must leave the row pending");

        OutboxRelay healthy = new OutboxRelay(store, event -> { });
        healthy.sweep(100);
        assertEquals("SENT", store.outboxStatus(tradeId),
                "an acknowledged send retires the row");
    }

    /**
     * Fails if a deadline is not found by the sweep. A row whose due time has
     * passed must be visible to a worker that never received a delay message.
     */
    @Test
    void theSweepFindsADueDeadlineRow() {
        service.beginPayment(checkoutId, subject, new Money(PAYABLE), QUOTE_VERSION, "pay-1");

        assertTrue(store.dueBefore(Instant.parse("2026-12-06T09:59:00Z")).isEmpty(),
                "a future deadline is not due");
        assertEquals(1, store.dueBefore(Instant.parse("2026-12-06T10:20:00Z")).size(),
                "a passed deadline is due");
    }

    /**
     * Fails if the inbox cannot recognise a redelivery. The unique key is the
     * deduplicator; the second claim must report that it was already applied.
     */
    @Test
    void aRedeliveredEventIsRecognisedByTheInbox() {
        JdbcInboxDeduplicator inbox = new JdbcInboxDeduplicator(store.dataSource());
        String eventId = OutboxPublisher.eventId("FULFILLMENT_DUE", "trade:9001");

        assertTrue(inbox.claim("trade-fulfilment", eventId), "the first delivery is applied");
        assertTrue(!inbox.claim("trade-fulfilment", eventId), "the redelivery is a no-op");
        assertTrue(inbox.claim("trade-other", eventId), "a different consumer applies it independently");
    }

    // ---- helpers ----

    /**
     * Stocks a SKU, holds {@code quantity} of it for this test's checkout, and
     * links the hold to the checkout — the state a confirmed order is in.
     */
    private long seedReservedCheckout(long stock, long quantity) {
        long sku = 500000L + System.nanoTime() % 400000;
        store.stockIn(sku, stock);
        long reservationId = store.reserveFor(sku, quantity, subject + ":op:" + sku);
        store.linkReservation(checkoutId, reservationId);
        return sku;
    }

    private static void applyMigration(String resource) throws IOException, SQLException {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String sql : MigrationSql.statements(resource)) {
                statement.execute(sql);
            }
        }
    }
}
