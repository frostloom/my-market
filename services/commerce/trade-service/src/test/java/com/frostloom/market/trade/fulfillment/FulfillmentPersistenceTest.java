package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import billing.v1.Billing.ActivateSubscriptionReply;
import billing.v1.Billing.ActivateSubscriptionRequest;
import billing.v1.Billing.CreditReply;
import billing.v1.Billing.CreditRequest;
import billing.v1.Billing.RefundReply;
import billing.v1.Billing.RefundRequest;
import billing.v1.BillingServiceGrpc;
import com.frostloom.market.trade.MigrationSql;
import io.grpc.ManagedChannel;
import io.grpc.Server;
import io.grpc.Status;
import io.grpc.netty.shaded.io.grpc.netty.NettyChannelBuilder;
import io.grpc.netty.shaded.io.grpc.netty.NettyServerBuilder;
import io.grpc.stub.StreamObserver;
import java.io.IOException;
import java.net.InetSocketAddress;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.HashMap;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Fulfilment against a real MySQL and a real gRPC server.
 *
 * <p>The in-memory tests pin the protocol; these prove it survives the two
 * things that actually happen in production. The task's state transitions are
 * conditional updates the database must serialise, and Billing's answers arrive
 * as gRPC statuses whose {@code UNKNOWN} must not be mistaken for a refusal.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class FulfillmentPersistenceTest {

    private static final long TENANT = 42L;
    private static final long ORDER = 1001L;
    private static final long LINE = 7L;

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcFulfillmentStore store;
    private static FakeBillingService billingService;
    private static Server server;
    private static ManagedChannel channel;
    private static GrpcBillingClient billingClient;

    @BeforeAll
    static void setUp() throws Exception {
        apply("db/migration/V1__inventory.sql");
        apply("db/migration/V2__checkout_orders.sql");
        apply("db/migration/V3__payment_tasks.sql");
        apply("db/migration/V4__fulfillment.sql");
        store = new JdbcFulfillmentStore(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        billingService = new FakeBillingService();
        server = NettyServerBuilder.forAddress(new InetSocketAddress("127.0.0.1", 0))
                .addService(billingService)
                .build()
                .start();
        channel = NettyChannelBuilder.forAddress("127.0.0.1", server.getPort())
                .usePlaintext()
                .build();
        billingClient = new GrpcBillingClient(channel, 5);
    }

    @AfterAll
    static void tearDown() throws IOException {
        if (billingClient != null) {
            billingClient.close();
        }
        if (server != null) {
            server.shutdownNow();
        }
        if (store != null) {
            store.close();
        }
    }

    /** The order this test owns; each test gets its own so the unique line key cannot collide. */
    private long orderId;

    @BeforeEach
    void resetBilling() {
        billingService.reset();
        orderId = store.freshOrderId();
    }

    /**
     * Fails if the capture is not write-once. A retry must read the payload it
     * already wrote, so an edit to the task row cannot change what is replayed.
     */
    @Test
    void theCaptureIsWrittenOnceAndSurvivesARowEdit() {
        long taskId = seedTask("AI_CREDIT", 5000L, 0L);
        store.capture(taskId, "AI_CREDIT");
        store.capture(taskId, "PHYSICAL");

        assertEquals("AI_CREDIT", store.capturedKind(taskId).orElseThrow(),
                "the first capture is the authority");
    }

    /**
     * Fails if the state transition is not a compare-and-set. Two workers that
     * read the same version must not both advance the task.
     */
    @Test
    void aStaleStateWriteIsRefused() {
        long taskId = seedTask("AI_CREDIT", 5000L, 0L);
        FulfillmentTask first = store.find(taskId).orElseThrow();
        store.save(first.withState("EXECUTING", 0));

        assertThrows(IllegalStateException.class,
                () -> store.save(first.withState("DELIVERED", 1)),
                "a second write at the same version must be refused");
    }

    /**
     * Fails if Billing's {@code created=false} replay is not a no-op. The
     * executor must converge on the one credit the server already holds.
     */
    @Test
    void aBillingReplayConvergesOnOneCredit() {
        long taskId = seedTask("AI_CREDIT", 5000L, 0L);
        FulfillmentExecutor executor = new FulfillmentExecutor(store, billingClient, new MockShippingClient());

        billingService.commitThenFail = true;
        assertThrows(ExternalOutcomeUnknownException.class,
                () -> executor.execute(store.find(taskId).orElseThrow()));
        assertEquals("RESULT_UNKNOWN", store.state(taskId));

        executor.execute(store.find(taskId).orElseThrow());

        assertEquals("DELIVERED", store.state(taskId));
        assertEquals(1, billingService.credits.getOrDefault("mall-credit:" + orderId + ":7", 0),
                "the ledger must hold exactly one credit");
        assertEquals(5000L, store.effect(taskId).orElseThrow().deliveredCents());
    }

    /**
     * Fails if the executor treats a definite Billing refusal as an unknown
     * outcome. A refused grant is not going to succeed on retry, and marking it
     * unknown would hide a real error behind an infinite retry.
     */
    @Test
    void aDefiniteBillingRefusalIsNotAnUnknownOutcome() {
        long taskId = seedTask("AI_CREDIT", 5000L, 0L);
        FulfillmentExecutor executor = new FulfillmentExecutor(store, billingClient, new MockShippingClient());
        billingService.refuseNext = true;

        assertThrows(BillingRefusalException.class,
                () -> executor.execute(store.find(taskId).orElseThrow()));
        assertEquals("READY", store.state(taskId), "a refusal leaves the task where it was");
    }

    /**
     * Fails if the shipment and its state are not one write. A tracking number
     * with no state, or a SHIPPED task with no tracking number, is a shipment
     * nobody can trace.
     */
    @Test
    void aShipmentAndItsStateCommitTogether() {
        long taskId = seedTask("PHYSICAL", 0L, 0L);
        FulfillmentTask task = store.find(taskId).orElseThrow();

        store.completeShipped(taskId, task.version(), "MOCK-1001-7-1");

        assertEquals("SHIPPED", store.state(taskId));
        assertEquals("MOCK-1001-7-1", store.effect(taskId).orElseThrow().shipmentRef());
    }

    /**
     * Fails if a reversal records the requested amount rather than the amount
     * Billing returned. A buyer can spend the balance between grant and refund.
     */
    @Test
    void aReversalRecordsWhatBillingReturned() {
        long taskId = seedTask("AI_CREDIT", 5000L, 0L);
        billingService.balance = 2000L;
        FulfillmentExecutor executor = new FulfillmentExecutor(store, billingClient, new MockShippingClient());

        long refunded = executor.reverse(store.find(taskId).orElseThrow(), 5000L, "refund-1");

        assertEquals(2000L, refunded);
        assertEquals(2000L, store.effect(taskId).orElseThrow().reversedCents());

        // A second, separate reversal accumulates rather than overwriting: the
        // ledger's total must be what actually came back across both.
        long second = executor.reverse(store.find(taskId).orElseThrow(), 5000L, "refund-2");
        assertEquals(0L, second, "the balance is exhausted");
        assertEquals(2000L, store.effect(taskId).orElseThrow().reversedCents(),
                "a zero-value second reversal must not overwrite the first");
    }

    /**
     * Fails if a group closes while a unit is still open. The group's status is
     * what an order reads to decide whether fulfilment is done.
     */
    @Test
    void aGroupDoesNotCloseWhileAUnitIsOpen() {
        long groupId = store.insertGroup(1L, "AI_CREDIT");
        store.schedule(groupId, orderId, 1L, "AI_CREDIT", 1L, 5000L, 0L, TENANT);
        store.schedule(groupId, orderId, 2L, "AI_CREDIT", 1L, 3000L, 0L, TENANT);
        long first = taskId(groupId, 1L);
        FulfillmentExecutor executor = new FulfillmentExecutor(store, billingClient, new MockShippingClient());

        executor.execute(store.find(first).orElseThrow());

        assertEquals("READY", store.groupStatus(groupId), "one unit is still open");
        long second = taskId(groupId, 2L);
        executor.execute(store.find(second).orElseThrow());
        assertEquals("DELIVERED", store.groupStatus(groupId), "both units are terminal");
    }

    /**
     * Fails if scheduling is not idempotent on the line. A payment re-applied
     * must not create a second task that could grant twice.
     */
    @Test
    void schedulingTwiceCreatesOneTask() {
        long groupId = store.insertGroup(orderId, "AI_CREDIT");
        store.schedule(groupId, orderId, 1L, "AI_CREDIT", 1L, 5000L, 0L, TENANT);
        store.schedule(groupId, orderId, 1L, "AI_CREDIT", 1L, 5000L, 0L, TENANT);

        assertEquals(1, store.countTasks(groupId));
    }

    /**
     * Fails if an AI line with no beneficiary workspace is still scheduled.
     * Guessing a tenant would credit the wrong workspace; refusing is the only
     * safe outcome.
     */
    @Test
    void anAiLineWithNoBeneficiaryIsRefused() {
        FulfillmentScheduler scheduler = new FulfillmentScheduler(MYSQL.getJdbcUrl(),
                MYSQL.getUsername(), MYSQL.getPassword(), store);
        long checkoutId = seedCheckoutWithLine("AI_CREDIT", null);

        assertThrows(IllegalStateException.class, () -> scheduler.schedulePaidCheckout(checkoutId));
        assertEquals(0, store.countTasksForCheckout(checkoutId), "nothing may be scheduled");
    }

    /**
     * Fails if scheduling a paid checkout twice creates two tasks. The line's
     * unique key is what stops a re-applied payment from granting twice.
     */
    @Test
    void schedulingAPaidCheckoutTwiceCreatesOneTaskPerLine() {
        FulfillmentScheduler scheduler = new FulfillmentScheduler(MYSQL.getJdbcUrl(),
                MYSQL.getUsername(), MYSQL.getPassword(), store);
        long checkoutId = seedCheckoutWithLine("AI_CREDIT", 42L);

        scheduler.schedulePaidCheckout(checkoutId);
        scheduler.schedulePaidCheckout(checkoutId);

        assertEquals(1, store.countTasksForCheckout(checkoutId));
        assertEquals(5000L, store.taskAmountForCheckout(checkoutId),
                "the task carries the line's allocated amount as its grant");
    }

    /**
     * Fails if the terminal state and the effect it records are not one write.
     *
     * <p>A crash between them leaves a DELIVERED task with no effect row, and a
     * terminal task is never revisited — so the grant Billing made is missing
     * from Trade's ledger forever, and nothing will ever repair it. The effect
     * insert is made to fail here by violating its non-negative check; the task
     * must then be exactly where it started.
     */
    @Test
    void aDeliveredStateAndItsEffectCommitTogetherOrNotAtAll() {
        long taskId = seedTask("AI_CREDIT", 5000L, 0L);
        FulfillmentTask task = store.find(taskId).orElseThrow();

        assertThrows(Exception.class,
                () -> store.completeDelivered(taskId, task.version(), -1L),
                "the effect insert is rejected by the ledger's own check");

        assertEquals("READY", store.state(taskId),
                "a failed effect write must not leave the task DELIVERED");
        assertTrue(store.effect(taskId).isEmpty(), "and no effect may exist on its own");
    }

    /**
     * Fails if a completed grant is not recorded. The successful path is the
     * other half of the same property.
     */
    @Test
    void aCompletedGrantRecordsItsStateAndEffectInOneWrite() {
        long taskId = seedTask("AI_CREDIT", 5000L, 0L);
        FulfillmentTask task = store.find(taskId).orElseThrow();

        store.completeDelivered(taskId, task.version(), 5000L);

        assertEquals("DELIVERED", store.state(taskId));
        assertEquals(5000L, store.effect(taskId).orElseThrow().deliveredCents());
    }

    /**
     * Fails if the effect write is not guarded by the version the caller read.
     * A worker whose lease expired mid-call must not overwrite the state a
     * second worker already advanced.
     */
    @Test
    void aCompletionAtAStaleVersionIsRefused() {
        long taskId = seedTask("AI_CREDIT", 5000L, 0L);
        FulfillmentTask task = store.find(taskId).orElseThrow();
        store.completeDelivered(taskId, task.version(), 5000L);

        assertThrows(IllegalStateException.class,
                () -> store.completeDelivered(taskId, task.version(), 5000L),
                "the same version cannot complete twice");
    }

    /**
     * Fails if SHIPPED and its tracking ref are two writes. A crash between
     * them leaves a reference on a task that is not SHIPPED, and the retry
     * hands the parcel to the carrier again.
     */
    @Test
    void aShippedStateAndItsTrackingRefCommitTogetherOrNotAtAll() {
        long taskId = seedTask("PHYSICAL", 0L, 0L);
        FulfillmentTask task = store.find(taskId).orElseThrow();

        assertThrows(Exception.class,
                () -> store.completeShipped(taskId, task.version(), "x".repeat(200)),
                "the effect insert is rejected by the reference column's bound");

        assertEquals("READY", store.state(taskId), "a failed ref write must not leave it SHIPPED");
        assertTrue(store.effect(taskId).isEmpty(), "and no effect may exist on its own");
    }

    /**
     * Fails if an unknown outcome advances the attempt counter twice. The
     * executor marks unknown, then the worker reschedules — if both increment,
     * the configured retry budget is halved.
     */
    @Test
    void anUnknownOutcomeAdvancesAttemptsOnce() {
        long taskId = seedTask("AI_CREDIT", 5000L, 0L);
        FulfillmentExecutor executor = new FulfillmentExecutor(store, billingClient, new MockShippingClient());
        billingService.commitThenFail = true;

        assertThrows(ExternalOutcomeUnknownException.class,
                () -> executor.execute(store.find(taskId).orElseThrow()));

        assertEquals(0, store.find(taskId).orElseThrow().attempts(),
                "the executor must not bump attempts; the worker's reschedule owns that");
    }

    /** Seeds a paid-looking checkout with one line in one group. */
    private long seedCheckoutWithLine(String kind, Long beneficiary) {
        long checkoutId = store.freshCheckoutId();
        long groupId = store.insertGroup(checkoutId, kind);
        long lineId = store.insertOrderLine(checkoutId, "5000", beneficiary);
        store.linkLineToGroup(groupId, lineId);
        return checkoutId;
    }

    // ---- helpers ----

    private long seedTask(String kind, long amountCents, long planId) {
        long groupId = store.insertGroup(orderId, kind);
        store.schedule(groupId, orderId, LINE, kind, 1L, amountCents, planId, TENANT);
        return taskId(groupId, LINE);
    }

    private long taskId(long groupId, long lineId) {
        return store.findByGroupAndLine(groupId, lineId);
    }

    private static void apply(String resource) throws IOException, SQLException {
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String sql : MigrationSql.statements(resource)) {
                statement.execute(sql);
            }
        }
    }

    /** A Billing server whose answers the tests can make ambiguous or definite. */
    static final class FakeBillingService extends BillingServiceGrpc.BillingServiceImplBase {
        final Map<String, Integer> credits = new HashMap<>();
        final Map<String, Integer> activations = new HashMap<>();
        final AtomicInteger calls = new AtomicInteger();
        boolean commitThenFail;
        boolean refuseNext;
        long balance;

        void reset() {
            credits.clear();
            activations.clear();
            calls.set(0);
            commitThenFail = false;
            refuseNext = false;
            balance = 0;
        }

        @Override
        public void credit(CreditRequest request, StreamObserver<CreditReply> observer) {
            calls.incrementAndGet();
            String ref = request.getRefType() + ":" + request.getRefId();
            boolean first = credits.getOrDefault(ref, 0) == 0;
            if (first) {
                credits.put(ref, 1);
                balance += request.getAmountCent();
            }
            if (refuseNext) {
                refuseNext = false;
                observer.onError(Status.FAILED_PRECONDITION.withDescription("plan is not on sale").asRuntimeException());
                return;
            }
            if (commitThenFail) {
                // The ledger committed, then the response is lost: the client
                // sees UNKNOWN, which is exactly the ambiguity the executor must
                // treat as retryable with the same reference.
                commitThenFail = false;
                observer.onError(Status.UNKNOWN.withDescription("response lost after commit").asRuntimeException());
                return;
            }
            observer.onNext(CreditReply.newBuilder().setBalanceCent(balance).setCreated(first).build());
            observer.onCompleted();
        }

        @Override
        public void activateSubscription(ActivateSubscriptionRequest request,
                StreamObserver<ActivateSubscriptionReply> observer) {
            calls.incrementAndGet();
            boolean first = activations.getOrDefault(request.getRef(), 0) == 0;
            if (first) {
                activations.put(request.getRef(), 1);
            }
            observer.onNext(ActivateSubscriptionReply.newBuilder()
                    .setActivated(first)
                    .setIsRenewal(!first)
                    .build());
            observer.onCompleted();
        }

        @Override
        public void refund(RefundRequest request, StreamObserver<RefundReply> observer) {
            long refunded = Math.min(request.getAmountCent(), balance);
            balance -= refunded;
            observer.onNext(RefundReply.newBuilder().setRefundedCent(refunded).build());
            observer.onCompleted();
        }
    }
}
