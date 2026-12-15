package com.frostloom.market.trade.analytics;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.frostloom.market.analytics.AnalyticsFact;
import com.frostloom.market.analytics.CommerceFacts;
import com.frostloom.market.analytics.JdbcAnalyticsFactOutbox;
import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.Money;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.merchant.ShopMembershipService;
import com.frostloom.market.trade.MigrationSql;
import com.frostloom.market.trade.aftersale.AfterSaleDecision;
import com.frostloom.market.trade.aftersale.AfterSaleService;
import com.frostloom.market.trade.aftersale.JdbcAfterSaleStore;
import com.frostloom.market.trade.aftersale.RefundChannel;
import com.frostloom.market.trade.checkout.BeneficiaryWorkspacePort;
import com.frostloom.market.trade.checkout.CartLine;
import com.frostloom.market.trade.checkout.CartRepository;
import com.frostloom.market.trade.checkout.CheckoutPreview;
import com.frostloom.market.trade.checkout.CheckoutService;
import com.frostloom.market.trade.checkout.CouponPort;
import com.frostloom.market.trade.checkout.CouponSettlement;
import com.frostloom.market.trade.checkout.InventoryPort;
import com.frostloom.market.trade.checkout.JdbcCheckoutRepository;
import com.frostloom.market.trade.checkout.JdbcOutboxPort;
import com.frostloom.market.trade.checkout.OfferReader;
import com.frostloom.market.trade.checkout.ShippingSelection;
import com.frostloom.market.trade.fulfillment.BillingPort;
import com.frostloom.market.trade.fulfillment.FulfillmentRef;
import com.frostloom.market.trade.order.Checkout;
import com.frostloom.market.trade.payment.JdbcPaymentStore;
import com.frostloom.market.trade.payment.PaymentChannel;
import com.frostloom.market.trade.payment.PaymentService;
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
import java.util.Map;
import java.util.Optional;
import java.util.OptionalLong;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.function.Supplier;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.transaction.support.TransactionTemplate;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Trade facts against a real MySQL: each committed fact is written in the same
 * transaction as its business state, carries the catalogue anchors, and does
 * not outlive a rolled-back write.
 */
@Testcontainers
class TradeAnalyticsFactsPersistenceTest {

    private static final ObjectMapper JSON = new ObjectMapper();
    private static final Instant NOW = Instant.parse("2026-12-15T10:00:00Z");
    private static final Clock CLOCK = Clock.fixed(NOW, ZoneOffset.UTC);

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static DriverManagerDataSource dataSource;
    private static JdbcTemplate jdbc;
    private static JdbcAnalyticsFactOutbox factOutbox;
    private static JdbcTradeFactRecorder recorder;

    @BeforeAll
    static void setUp() throws Exception {
        for (String migration : new String[] {
                "db/migration/V1__inventory.sql",
                "db/migration/V2__checkout_orders.sql",
                "db/migration/V3__payment_tasks.sql",
                "db/migration/V4__fulfillment.sql",
                "db/migration/V5__aftersale_refund.sql",
                "db/migration/V7__aftersale_command_key.sql",
                "db/migration/V8__inventory_movement.sql",
                "db/migration/V9__cart.sql",
                "db/migration/V10__checkout_reservation.sql",
                "db/migration/V12__checkout_coupon.sql",
                "db/migration/V1__account_merchant.sql",
                "db/migration/V7__analytics_outbox.sql"}) {
            apply(migration);
        }
        dataSource = new DriverManagerDataSource(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        dataSource.setDriverClassName("com.mysql.cj.jdbc.Driver");
        jdbc = new JdbcTemplate(dataSource);
        factOutbox = new JdbcAnalyticsFactOutbox(dataSource);
        recorder = new JdbcTradeFactRecorder(dataSource, factOutbox);
        jdbc.update("INSERT INTO merchant (id, subject_id, name, status, version)"
                + " VALUES (5, 'merchant-owner', '测试商户', 'ACTIVE', 1)");
        jdbc.update("INSERT INTO shop (id, merchant_id, name, status, version)"
                + " VALUES (7, 5, '测试店铺', 'ACTIVE', 1)");
        jdbc.update("INSERT INTO inventory_ledger (sku_id, ordinary_available, traceable_total)"
                + " VALUES (42, 100, 100)");
    }

    @Test
    void checkoutConfirmWritesCheckoutConfirmedInTheSameTransaction() throws Exception {
        CheckoutService.CheckoutTransactions transactions = transactions();
        JdbcCheckoutRepository checkouts = new JdbcCheckoutRepository(dataSource);
        JdbcOutboxPort outbox = new JdbcOutboxPort(dataSource);
        String buyer = "checkout-buyer-" + System.nanoTime();
        CheckoutService service = new CheckoutService(cartWith(buyer), offerReader(),
                checkouts, inventory(), outbox, CLOCK, workspaces(), CouponPort.none(), recorder,
                transactions);

        CheckoutPreview preview = service.preview(buyer, null, new ShippingSelection("flat", 800L));
        Checkout confirmed = service.confirm(buyer, preview.previewId(), preview.hash(), "confirm-1");

        List<String> rows = jdbc.query(
                "SELECT envelope_json FROM analytics_outbox WHERE event_type = 'CheckoutConfirmed'"
                        + " AND JSON_UNQUOTE(JSON_EXTRACT(envelope_json, '$.business_id')) = ?",
                (rs, rowNum) -> rs.getString(1), Long.toString(confirmed.checkoutId()));
        assertEquals(1, rows.size());
        JsonNode envelope = JSON.readTree(rows.get(0));
        JsonNode payload = envelope.get("payload");
        assertEquals("CheckoutConfirmed", envelope.get("type").asText());
        assertEquals("commerce/trade", envelope.get("domain_owner").asText());
        assertEquals("v1", envelope.get("version").asText());
        assertEquals("fact", envelope.get("kind").asText());
        assertEquals("checkout:" + confirmed.checkoutId() + ":merchant-order:"
                + confirmed.merchantOrders().get(0).merchantOrderId(),
                envelope.get("idempotency_key").asText());
        assertEquals(buyer, payload.get("buyer_subject_id").asText());
        assertEquals(Long.toString(confirmed.checkoutId()), payload.get("checkout_id").asText());
        assertEquals(Long.toString(confirmed.merchantOrders().get(0).merchantOrderId()),
                payload.get("merchant_order_id").asText());
        assertEquals("7", payload.get("shop_id").asText());
        assertEquals("5", payload.get("merchant_id").asText(),
                "merchant id is read from the shop authority");
        assertEquals(NOW.plus(java.time.Duration.ofMinutes(15)).toString(),
                payload.get("payment_deadline").asText());
        JsonNode line = payload.get("lines").get(0);
        assertEquals(1, line.get("line_no").asInt());
        assertEquals("42", line.get("product_id").asText());
        assertEquals(2, line.get("quantity").asInt());
        assertEquals(4780L, line.get("paid_amount_rmb_minor").asLong(), "allocated includes shipping share");
        assertEquals(Long.toString(confirmed.fulfillmentGroups().get(0).groupId()),
                line.get("fulfillment_group_id").asText());
        assertEquals("PENDING", jdbc.queryForObject(
                "SELECT status FROM analytics_outbox WHERE event_type = 'CheckoutConfirmed'"
                        + " AND JSON_UNQUOTE(JSON_EXTRACT(envelope_json, '$.business_id')) = ?", String.class,
                Long.toString(confirmed.checkoutId())));
    }

    @Test
    void aFailedFactWriteRollsBackTheCheckoutAndTheFact() {
        String buyer = "rollback-buyer-" + System.nanoTime();
        CheckoutService service = new CheckoutService(cartWith(buyer), offerReader(),
                new JdbcCheckoutRepository(dataSource), inventory(), new JdbcOutboxPort(dataSource),
                CLOCK, workspaces(), CouponPort.none(),
                new TradeFactRecorder() {
                    @Override
                    public void checkoutConfirmed(Checkout checkout, String buyerSubjectId,
                            Instant occurredAt, Instant paymentDeadline) {
                        throw new IllegalStateException("analytics writer is down");
                    }

                    @Override
                    public void paymentSucceeded(long checkoutId, long paymentAttemptId,
                            String subjectId, long paidAmountMinor, String currency,
                            boolean validCheckoutPayment, Instant occurredAt) {
                    }

                    @Override
                    public void refundSucceeded(long refundId, long merchantOrderId, int lineNo,
                            long checkoutId, String subjectId, long shopId, long productId,
                            int refundedQuantity, long refundMinor, String refundKind,
                            Instant occurredAt) {
                    }
                }, transactions());

        CheckoutPreview preview = service.preview(buyer, null, new ShippingSelection("flat", 800L));
        assertThrows(IllegalStateException.class,
                () -> service.confirm(buyer, preview.previewId(), preview.hash(), "confirm-fail"));

        Integer checkouts = jdbc.queryForObject(
                "SELECT COUNT(*) FROM checkout WHERE subject_id = ?", Integer.class, buyer);
        assertEquals(0, checkouts);
        Integer facts = jdbc.queryForObject(
                "SELECT COUNT(*) FROM analytics_outbox WHERE event_type = 'CheckoutConfirmed'"
                        + " AND JSON_UNQUOTE(JSON_EXTRACT(envelope_json, '$.payload.buyer_subject_id')) = ?",
                Integer.class, buyer);
        assertEquals(0, facts);
    }

    @Test
    void paymentCallbackWritesPaymentSucceededForValidAndClosedOrders() throws Exception {
        JdbcPaymentStore store = new JdbcPaymentStore(dataSource);
        JdbcAnalyticsFactOutbox checkedOutbox = new JdbcAnalyticsFactOutbox(dataSource);
        JdbcTradeFactRecorder paymentRecorder = new JdbcTradeFactRecorder(dataSource,
                checkedOutbox);
        PaymentService payments = new PaymentService(store, store, store, store,
                store::inTransaction, CLOCK,
                new CouponSettlement(CouponPort.none()), PaymentChannel.none(), paymentRecorder);

        String subject = "pay-buyer-" + System.nanoTime();
        store.insertCheckout(subject, 1990L, 1L);
        long checkoutId = store.lastCheckoutId();
        long tradeId = payments.beginPayment(checkoutId, subject, new Money(1990L), 1L, "pay-1");
        payments.handleCallback("mock", tradeId, new Money(1990L), "SUCCESS");
        payments.handleCallback("mock", tradeId, new Money(1990L), "SUCCESS");

        List<String> rows = jdbc.query(
                "SELECT envelope_json FROM analytics_outbox WHERE event_type = 'PaymentSucceeded'"
                        + " AND JSON_UNQUOTE(JSON_EXTRACT(envelope_json, '$.business_id')) = ?",
                (rs, rowNum) -> rs.getString(1), Long.toString(checkoutId));
        assertEquals(1, rows.size(), "a replayed callback settles and emits once");
        JsonNode envelope = JSON.readTree(rows.get(0));
        JsonNode payload = envelope.get("payload");
        assertEquals(Long.toString(checkoutId), payload.get("checkout_id").asText());
        assertEquals(Long.toString(tradeId), payload.get("payment_attempt_id").asText());
        assertEquals(subject, payload.get("buyer_subject_id").asText());
        assertEquals(1990L, payload.get("paid_amount_rmb_minor").asLong());
        assertEquals("RMB", payload.get("currency").asText());
        assertTrue(payload.get("valid_checkout_payment").asBoolean());
        assertEquals("PaymentSucceeded", envelope.get("type").asText());

        // A charge that lands after the order closed is a non-valid payment fact.
        String closedSubject = "closed-pay-buyer-" + System.nanoTime();
        store.insertCheckout(closedSubject, 1990L, 1L);
        long closedCheckoutId = store.lastCheckoutId();
        long closedTradeId = payments.beginPayment(closedCheckoutId, closedSubject,
                new Money(1990L), 1L, "pay-closed");
        jdbc.update("UPDATE checkout SET status = 'CLOSED' WHERE id = ?", closedCheckoutId);
        payments.handleCallback("mock", closedTradeId, new Money(1990L), "SUCCESS");

        List<String> closedRows = jdbc.query(
                "SELECT envelope_json FROM analytics_outbox WHERE event_type = 'PaymentSucceeded'"
                        + " AND JSON_UNQUOTE(JSON_EXTRACT(envelope_json, '$.business_id')) = ?",
                (rs, rowNum) -> rs.getString(1), Long.toString(closedCheckoutId));
        assertEquals(1, closedRows.size());
        JsonNode closedPayload = JSON.readTree(closedRows.get(0)).get("payload");
        assertFalse(closedPayload.get("valid_checkout_payment").asBoolean(),
                "a payment after close is recorded as a charge, not a valid checkout payment");
    }

    @Test
    void refundExecutionWritesRefundSucceededWithLineMetadata() throws Exception {
        String subject = "refund-buyer-" + System.nanoTime();
        long checkoutId = seedPaidCheckout(subject);
        long line1 = seedLine(checkoutId, 901L, 7L, 11L, 1, 1000L);
        long line2 = seedLine(checkoutId, 901L, 7L, 12L, 2, 2000L);
        JdbcAfterSaleStore store = new JdbcAfterSaleStore(dataSource);
        store.seedBudget(line1, 1, 1000L);
        store.seedBudget(line2, 2, 2000L);
        ShopMembershipService memberships = new ShopMembershipService((actor, shopId) ->
                "merchant-actor".equals(actor) && shopId == 7L
                        ? Optional.of(new com.frostloom.market.account.ShopMembership(actor, shopId,
                                "OWNER"))
                        : Optional.empty());
        BillingPort billing = new BillingPort() {
            @Override
            public CreditOutcome credit(long tenantId, long amountCents, FulfillmentRef ref) {
                throw new UnsupportedOperationException();
            }

            @Override
            public SubscriptionOutcome activateSubscription(long tenantId, long planId,
                    FulfillmentRef ref) {
                throw new UnsupportedOperationException();
            }

            @Override
            public RefundOutcome refund(long tenantId, long amountCents, String refundRef) {
                throw new UnsupportedOperationException();
            }

            @Override
            public CancellationOutcome cancelSubscription(long tenantId, String cancelRef) {
                throw new UnsupportedOperationException();
            }
        };
        RefundChannel channel = (requestId, amountCents, refundRef) -> amountCents;
        AfterSaleService service = new AfterSaleService(store, store, channel, billing,
                memberships, recorder, store::inTransaction);

        long requestId = service.requestAfterSale(subject, line2, 1, "damaged", "after-sale-1");
        service.merchantDecision("merchant-actor", requestId, AfterSaleDecision.APPROVE, 0L);
        service.executeRefund(requestId, 1L);

        List<String> rows = jdbc.query(
                "SELECT envelope_json FROM analytics_outbox WHERE event_type = 'RefundSucceeded'"
                        + " AND JSON_UNQUOTE(JSON_EXTRACT(envelope_json, '$.business_id')) = ?",
                (rs, rowNum) -> rs.getString(1), Long.toString(requestId));
        assertEquals(1, rows.size());
        JsonNode payload = JSON.readTree(rows.get(0)).get("payload");
        assertEquals(Long.toString(requestId), payload.get("refund_id").asText());
        assertEquals("901", payload.get("merchant_order_id").asText());
        assertEquals(2, payload.get("lineNo").asInt(), "line_no is 1-based within the merchant order");
        assertEquals(Long.toString(checkoutId), payload.get("checkout_id").asText());
        assertEquals(subject, payload.get("buyer_subject_id").asText());
        assertEquals("7", payload.get("shop_id").asText());
        assertEquals("12", payload.get("product_id").asText());
        assertEquals(1, payload.get("refunded_quantity").asInt());
        assertEquals(1000L, payload.get("refund_rmb_minor").asLong());
        assertEquals("paid-line-merchandise", payload.get("refund_kind").asText());
        assertEquals("SUCCEEDED", store.find(requestId).orElseThrow().status());
    }

    @Test
    void theRelayRetriesAnUnknownSendAndRetiresOnlyAnAcknowledgedRow() {
        jdbc.update("DELETE FROM analytics_outbox");
        AnalyticsFact fact = CommerceFacts.couponClaimed(555L, "buyer-1", 3L, 0L, NOW);
        factOutbox.record(fact);
        JdbcAnalyticsRelayStore store = new JdbcAnalyticsRelayStore(dataSource);
        AtomicInteger attempts = new AtomicInteger();
        List<AnalyticsOutboxRow> sent = new ArrayList<>();
        AnalyticsFactSender flaky = row -> {
            if (attempts.getAndIncrement() == 0) {
                throw new AnalyticsFactSender.AnalyticsSendException("broker timeout", null);
            }
            sent.add(row);
        };
        AnalyticsFactRelay relay = new AnalyticsFactRelay(store, flaky);

        assertEquals(0, relay.sweep(100));
        assertEquals("PENDING", status(fact.eventId()));
        assertEquals(1, attempts(fact.eventId()));

        assertEquals(1, relay.sweep(100));
        assertEquals("SENT", status(fact.eventId()));
        assertEquals(1, attempts(fact.eventId()));
        assertNotNull(fact.eventId());
        assertTrue(sent.stream().anyMatch(row -> row.eventId().equals(fact.eventId())
                && row.topic().equals("commerce.marketing.facts.v1")
                && row.partitionKey().equals("555")));
    }

    private static String status(String eventId) {
        return jdbc.queryForObject("SELECT status FROM analytics_outbox WHERE event_id = ?",
                String.class, eventId);
    }

    private static int attempts(String eventId) {
        Integer value = jdbc.queryForObject(
                "SELECT attempts FROM analytics_outbox WHERE event_id = ?", Integer.class, eventId);
        return value == null ? 0 : value;
    }

    private static CheckoutService.CheckoutTransactions transactions() {
        TransactionTemplate template = new TransactionTemplate(
                new DataSourceTransactionManager(dataSource));
        return new CheckoutService.CheckoutTransactions() {
            @Override
            public <T> T inTransaction(Supplier<T> body) {
                return template.execute(status -> body.get());
            }
        };
    }

    private static CartRepository cartWith(String buyer) {
        return new CartRepository() {
            @Override
            public List<CartLine> linesFor(String subjectId) {
                return List.of(new CartLine(42L, 42L, 7L, 2));
            }

            @Override
            public long versionFor(String subjectId) {
                return 1L;
            }

            @Override
            public void add(String subjectId, long skuId, long productId, long shopId,
                    int quantity, String idemKey) {
            }

            @Override
            public void setQuantity(String subjectId, long skuId, int quantity) {
            }

            @Override
            public void remove(String subjectId, long skuId) {
            }
        };
    }

    private static OfferReader offerReader() {
        return skuId -> Optional.of(new SellableOfferSnapshot(42L, 42L, 1990L, null,
                EntitlementKind.NONE));
    }

    private static InventoryPort inventory() {
        return new InventoryPort() {
            @Override
            public long reserve(String buyerSubjectId, long skuId, long quantity, String idemKey) {
                return 1L;
            }

            @Override
            public void release(long reservationId) {
            }

            @Override
            public void commit(long reservationId) {
            }
        };
    }

    private static BeneficiaryWorkspacePort workspaces() {
        return subjectId -> OptionalLong.empty();
    }

    private static final java.util.concurrent.atomic.AtomicLong NEXT_ID =
            new java.util.concurrent.atomic.AtomicLong(10000);

    private long seedPaidCheckout(String subject) {
        long id = NEXT_ID.getAndIncrement();
        jdbc.update("INSERT INTO checkout (id, subject_id, idem_key, payable_cents,"
                        + " shipping_method, shipping_fee_cents, status, quote_version,"
                        + " discount_cents) VALUES (?, ?, 'confirm', 3000, 'flat', 0, 'PAID', 1, 0)",
                id, subject);
        jdbc.update("INSERT INTO merchant_order (id, checkout_id, shop_id, payable_cents, status)"
                + " VALUES (901, ?, 7, 3000, 'PAID')", id);
        return id;
    }

    private long seedLine(long checkoutId, long merchantOrderId, long shopId, long productId,
            int quantity, long allocated) {
        long lineId = NEXT_ID.getAndIncrement();
        jdbc.update("INSERT INTO order_line (id, checkout_id, merchant_order_id, sku_id, product_id,"
                        + " shop_id, quantity, unit_price_cents, allocated_cents)"
                        + " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
                lineId, checkoutId, merchantOrderId, productId, productId, shopId, quantity,
                allocated / quantity, allocated);
        jdbc.update("INSERT INTO fulfillment_group (id, checkout_id, kind)"
                + " VALUES (?, ?, 'PHYSICAL') ON DUPLICATE KEY UPDATE kind = VALUES(kind)",
                checkoutId, checkoutId);
        jdbc.update("INSERT INTO fulfillment_group_line (group_id, line_id) VALUES (?, ?)",
                checkoutId, lineId);
        return lineId;
    }

    private static void apply(String migration) throws Exception {
        String sql;
        try (InputStream in = TradeAnalyticsFactsPersistenceTest.class.getClassLoader()
                .getResourceAsStream(migration)) {
            if (in == null) {
                throw new IllegalStateException(migration + " missing");
            }
            sql = new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
        try (Connection connection = DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                Statement statement = connection.createStatement()) {
            for (String part : MigrationSql.split(sql)) {
                statement.execute(part);
            }
        }
    }
}
