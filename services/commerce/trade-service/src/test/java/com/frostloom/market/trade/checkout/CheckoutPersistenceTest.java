package com.frostloom.market.trade.checkout;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.trade.MigrationSql;
import com.frostloom.market.trade.inventory.InventoryLedgerService;
import com.frostloom.market.trade.order.Checkout;
import com.frostloom.market.trade.order.FulfillmentGroup;
import com.frostloom.market.trade.order.MerchantOrder;
import com.frostloom.market.trade.order.JdbcOrderReader;
import com.frostloom.market.trade.order.OrderLine;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Instant;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The production adapters the checkout has been missing.
 *
 * <p>Everything below the domain was until now an in-memory fake: no offer
 * reader, no checkout store, no inventory port. These tests exercise the real
 * SQL against a real MySQL, because what is being pinned is precisely the
 * database behaviour — a read-only read of the catalog's published price, a
 * checkout whose lines and groups commit together, a preview that survives a
 * restart, an outbox event that is written once.
 *
 * <p>The catalog tables live in the {@code commerce} schema and the trade user
 * only has {@code SELECT} on the two it may read, mirroring production: a
 * cross-schema read is a grant, not a join.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class CheckoutPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static final String[] TRADE_MIGRATIONS = {
        "db/migration/V1__inventory.sql",
        "db/migration/V2__checkout_orders.sql",
        "db/migration/V3__payment_tasks.sql",
        "db/migration/V4__fulfillment.sql",
        "db/migration/V5__aftersale_refund.sql",
        "db/migration/V8__inventory_movement.sql",
        "db/migration/V9__cart.sql",
        "db/migration/V10__checkout_reservation.sql",
        "db/migration/V12__checkout_coupon.sql",
        "db/migration/V19__preview_consumption.sql",
        "db/migration/V20__checkout_shipping_address.sql",
        "db/migration/V21__after_sale_coupon_compensation.sql",
        "db/migration/V22__after_sale_evidence.sql",
    };

    private static final String[] COMMERCE_MIGRATIONS = {
        "db/migration/V2__catalog_pricing.sql",
        "db/migration/V5__catalog_entitlement_kind.sql",
        "db/migration/V10__product_details.sql",
        "db/migration/V16__product_category.sql",
        "db/migration/V17__product_sku.sql",
    };

    private static JdbcOfferReader offers;
    private static JdbcCheckoutRepository checkouts;
    private static JdbcOrderReader orders;
    private static JdbcOutboxPort outbox;
    private static JdbcInventoryPort inventory;
    private static InventoryLedgerService ledger;

    @BeforeAll
    static void setUp() throws Exception {
        for (String migration : TRADE_MIGRATIONS) {
            apply("trade", migration);
        }
        // The catalog schema and its grant are an operator's job, not the
        // application account's: the trade user must be unable to create or
        // widen its own access.
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("CREATE DATABASE commerce");
        }
        for (String migration : COMMERCE_MIGRATIONS) {
            applyAsRoot("commerce", migration);
        }
        // Granted after the tables exist: MySQL only records a table-level
        // grant for a table that is already there.
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("GRANT SELECT ON commerce.product TO 'trade'@'%'");
            statement.execute("GRANT SELECT ON commerce.product_sku TO 'trade'@'%'");
            statement.execute("GRANT SELECT ON commerce.sku_price TO 'trade'@'%'");
        }
        offers = new JdbcOfferReader(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        checkouts = new JdbcCheckoutRepository(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        org.springframework.jdbc.datasource.DriverManagerDataSource tradeSource =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        tradeSource.setDriverClassName("com.mysql.cj.jdbc.Driver");
        orders = new JdbcOrderReader(tradeSource,
                new com.frostloom.market.catalog.JdbcProductNameReader(tradeSource));
        outbox = new JdbcOutboxPort(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        ledger = new InventoryLedgerService(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        inventory = new JdbcInventoryPort(ledger);
    }

    @AfterAll
    static void tearDown() {
        if (offers != null) {
            offers.close();
            checkouts.close();
            orders.close();
            outbox.close();
            ledger.close();
        }
    }

    // ---- the offer reader: the catalog's published price, read-only ----

    /**
     * Fails if the offer stops reading the latest price version. A price is a
     * versioned row; reading an older one would sell at a price the merchant
     * has already replaced.
     */
    @Test
    void aPublishedProductIsOfferedAtItsLatestPrice() throws Exception {
        long product = seedProduct("PUBLISHED", false, null, "NONE");
        seedPrice(product, 1L, 1990L);
        seedPrice(product, 2L, 2990L);

        SellableOfferSnapshot offer = offers.offerFor(product).orElseThrow();

        assertEquals(product, offer.productId());
        assertEquals(product, offer.skuId(), "this release sells a product as one SKU");
        assertEquals(2990L, offer.priceCents(), "the latest version is the price");
        assertEquals(EntitlementKind.NONE, offer.entitlementKind());
    }

    /**
     * Fails if a draft can be bought. Only a published product is sellable; a
     * draft or a delisted product must read as no offer at all.
     */
    @Test
    void aDraftProductIsNotAnOffer() throws Exception {
        long product = seedProduct("DRAFT", false, null, "NONE");
        seedPrice(product, 1L, 1990L);

        assertTrue(offers.offerFor(product).isEmpty());
    }

    /**
     * Fails if an unpriced product is offered. A product with no price has no
     * amount to charge and must be refused before the preview is built.
     */
    @Test
    void aProductWithoutAPriceIsNotAnOffer() throws Exception {
        long product = seedProduct("PUBLISHED", false, null, "NONE");

        assertTrue(offers.offerFor(product).isEmpty());
    }

    /**
     * Fails if the offer loses the entitlement kind. An AI product's line must
     * land in its own fulfilment group; a snapshot that says NONE would ship it.
     */
    @Test
    void anAiOfferCarriesItsEntitlementKind() throws Exception {
        long product = seedProduct("PUBLISHED", true, "plan-topup-100", "CREDIT");
        seedPrice(product, 1L, 9900L);

        SellableOfferSnapshot offer = offers.offerFor(product).orElseThrow();

        assertEquals(EntitlementKind.CREDIT, offer.entitlementKind());
        assertEquals("plan-topup-100", offer.entitlementPlanRef());
    }

    // ---- the checkout store ----

    /**
     * Fails if the aggregate is not written whole. A checkout whose merchant
     * order or fulfilment group is missing is one the payment can never
     * schedule; the read-back is the proof the transaction committed all of it.
     */
    @Test
    void aSavedCheckoutReadsBackWhole() {
        String subject = "buyer-" + System.nanoTime();
        Checkout written = checkouts.save(sampleCheckout(), subject, "confirm-1", 4L, new ShippingSelection("flat", 800L));

        Checkout read = checkouts.findByIdemKey(subject, "confirm-1").orElseThrow();

        assertEquals(written.checkoutId(), read.checkoutId());
        assertEquals(2, read.lines().size());
        assertEquals(2, read.merchantOrders().size());
        assertEquals(2, read.fulfillmentGroups().size());
        assertEquals(written.payableCents(), read.payableCents());
        assertEquals(2, orders.find(read.checkoutId()).orElseThrow().lines().size(),
                "the order reader sees the same lines");
        assertEquals(subject, orders.find(read.checkoutId()).orElseThrow().subjectId());
    }

    /**
     * Fails if the coupon compensation rule is not frozen with the checkout.
     * A refund reads this snapshot; the template's current value must not
     * change what an already-confirmed order is owed.
     */
    @Test
    void aSavedCheckoutFreezesEachCouponsCompensationRule() {
        String subject = "buyer-" + System.nanoTime();
        Checkout checkout = sampleCheckout();
        checkouts.save(checkout, subject, "confirm-rules", 4L, new ShippingSelection("flat", 800L),
                Map.of(), 100L, List.of(55L, 56L), null, Map.of(55L, true, 56L, false));

        java.util.Map<Long, Boolean> frozen = new java.util.LinkedHashMap<>();
        try (Connection connection = open();
                var statement = connection.prepareStatement(
                        "SELECT coupon_id, compensable FROM checkout_coupon WHERE checkout_id = ?"
                                + " ORDER BY coupon_id")) {
            statement.setLong(1, checkout.checkoutId());
            try (var rs = statement.executeQuery()) {
                while (rs.next()) {
                    frozen.put(rs.getLong(1), rs.getBoolean(2));
                }
            }
        } catch (java.sql.SQLException failed) {
            throw new IllegalStateException(failed);
        }

        assertEquals(Map.of(55L, true, 56L, false), frozen,
                "the confirm-time rule is stored per coupon");
    }

    /**
     * Fails if the checkout forgets the shipping the buyer agreed to. The
     * checkout stores the method and the fee, so a later rate change cannot
     * rewrite what was paid for.
     */
    @Test
    void theCheckoutKeepsTheShippingItWasSavedWith() {
        String subject = "buyer-" + System.nanoTime();
        Checkout written = checkouts.save(sampleCheckout(), subject, "confirm-1", 4L,
                new ShippingSelection("express", 1500L));

        try (Connection connection = open()) {
            try (var statement = connection.prepareStatement(
                    "SELECT shipping_method, shipping_fee_cents FROM checkout WHERE id = ?")) {
                statement.setLong(1, written.checkoutId());
                try (var rs = statement.executeQuery()) {
                    assertTrue(rs.next());
                    assertEquals("express", rs.getString(1));
                    assertEquals(1500L, rs.getLong(2));
                }
            } catch (java.sql.SQLException failed) {
                throw new IllegalStateException(failed);
            }
        } catch (java.sql.SQLException failed) {
            throw new IllegalStateException(failed);
        }
    }

    /**
     * Fails if a retried confirm writes a second checkout. The idempotency key
     * is the buyer's command; the same command returns the checkout it made.
     */
    @Test
    void aRetriedSaveReturnsTheOriginalCheckout() {
        String subject = "buyer-" + System.nanoTime();

        Checkout first = checkouts.save(sampleCheckout(), subject, "confirm-1", 4L, new ShippingSelection("flat", 800L));
        Checkout replay = checkouts.save(sampleCheckout(), subject, "confirm-1", 4L, new ShippingSelection("flat", 800L));

        assertEquals(first.checkoutId(), replay.checkoutId());
        assertEquals(1, orders.listFor(subject).size(), "one order, not two");
    }

    /**
     * Fails if ids are derived from {@code MAX(id)+1}. Two concurrent confirms
     * would read the same maximum and derive the same id; the sequence never
     * hands one out twice.
     */
    @Test
    void concurrentIdRequestsNeverCollide() throws Exception {
        int racers = 8;
        ExecutorService pool = Executors.newFixedThreadPool(racers);
        CountDownLatch start = new CountDownLatch(1);
        Set<Long> ids = ConcurrentHashMap.newKeySet();
        List<Future<?>> futures = new ArrayList<>();
        try {
            for (int i = 0; i < racers; i++) {
                futures.add(pool.submit(() -> {
                    start.await();
                    ids.add(checkouts.nextId());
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

        assertEquals(racers, ids.size(), "every id is distinct: " + ids);
    }

    /**
     * Fails if a preview is not stored. Confirm runs on another instance than
     * the preview routinely, so the snapshot must survive the process that
     * built it.
     */
    @Test
    void aPreviewSurvivesTheProcessThatBuiltIt() {
        String subject = "buyer-" + System.nanoTime();
        long previewId = checkouts.nextId();
        Instant expiresAt = Instant.parse("2026-12-06T10:15:00Z");
        PreviewLine line = new PreviewLine(1L, 41L, 41L, 7L, 2L, 1990L, 3980L, null,
                EntitlementKind.NONE, 0L);
        Map<Long, String> planRefs = new LinkedHashMap<>();
        planRefs.put(41L, null);
        PreviewSnapshot snapshot = new PreviewSnapshot(subject, 9L, "abc123", 9L,
                new ShippingSelection("flat", 800L), expiresAt, planRefs, List.of(line), List.of(),
                0L, List.of());

        checkouts.savePreview(previewId, snapshot);
        PreviewSnapshot read = checkouts.findPreview(previewId).orElseThrow();

        assertEquals(subject, read.subjectId());
        assertEquals(9L, read.cartVersion());
        assertEquals("abc123", read.hash());
        assertEquals("flat", read.shipping().method());
        assertEquals(800L, read.shipping().feeCents());
        assertEquals(expiresAt.toEpochMilli(), read.expiresAt().toEpochMilli());
        assertEquals(1, read.lines().size());
        assertEquals(3980L, read.lines().get(0).allocatedCents());
        assertTrue(read.planRefs().containsKey(41L), "a physical line still records its (null) plan");
    }

    /**
     * Fails if the stored preview drops the selected beneficiary workspace.
     * Confirm reads the snapshot on another instance and must re-check the
     * same workspace the buyer chose.
     */
    @Test
    void aPreviewSnapshotKeepsTheBeneficiaryWorkspace() {
        String subject = "buyer-ws-" + System.nanoTime();
        long previewId = checkouts.nextId();
        Instant expiresAt = Instant.parse("2026-12-06T10:15:00Z");
        PreviewLine line = new PreviewLine(1L, 41L, 41L, 7L, 2L, 1990L, 3980L, "plan-enterprise",
                EntitlementKind.CREDIT, 7345L);
        Map<Long, String> planRefs = new LinkedHashMap<>();
        planRefs.put(41L, "plan-enterprise");
        PreviewSnapshot snapshot = new PreviewSnapshot(subject, 9L, "abc123", 9L,
                new ShippingSelection("flat", 800L), expiresAt, planRefs, List.of(line), List.of(),
                0L, List.of());

        checkouts.savePreview(previewId, snapshot);
        PreviewSnapshot read = checkouts.findPreview(previewId).orElseThrow();

        assertEquals(7345L, read.lines().get(0).beneficiaryWorkspaceId());
    }

    // ---- the outbox ----

    /**
     * Fails if a re-enqueued event writes a second row. The event id is stable
     * for one logical event, so the relay would deliver it twice.
     */
    @Test
    void anOutboxEventIsWrittenOnce() {
        long checkoutId = checkouts.nextId();

        outbox.enqueue("PAYMENT_DUE", checkoutId, "checkout:" + checkoutId);
        outbox.enqueue("PAYMENT_DUE", checkoutId, "checkout:" + checkoutId);

        assertEquals(1, outbox.countByAggregate(checkoutId));
    }

    /**
     * Fails if the stored payload is built by pasting the reference into JSON.
     *
     * <p>The references the app enqueues today ({@code checkout:42}) contain no
     * JSON metacharacter, so the concatenation works by accident. The port
     * accepts any string, and a quote or a backslash in one would store a
     * payload that is not JSON — a row the relay fails on at every delivery and
     * nobody can repair. Encoding is what makes the payload true for every
     * reference the port admits, not just today's.
     */
    @Test
    void anOutboxPayloadIsEncodedJson() throws Exception {
        long checkoutId = checkouts.nextId();
        String awkward = "checkout:\"42\"\\";

        outbox.enqueue("PAYMENT_DUE", checkoutId, awkward);

        String payload = outbox.payloadOf(checkoutId);
        var parsed = new com.fasterxml.jackson.databind.ObjectMapper().readTree(payload);
        assertEquals(awkward, parsed.get("ref").asText(), "the reference survived a round trip");
    }

    // ---- the inventory port ----

    /**
     * Fails if the reservation is not scoped by buyer. Two buyers who happen to
     * send the same operation id must not share one reservation.
     */
    @Test
    void aReservationIsScopedToItsBuyer() {
        long sku = 770000L + System.nanoTime() % 100000;
        ledger.stockIn(sku, 10, "seed", "seed-" + sku);

        long first = inventory.reserve("buyer-a", sku, 1, "op-1");
        long second = inventory.reserve("buyer-b", sku, 1, "op-1");
        long replay = inventory.reserve("buyer-a", sku, 1, "op-1");

        assertNotEquals(first, second, "one key, two buyers, two reservations");
        assertEquals(first, replay, "the same buyer's retry is the same reservation");
        assertEquals(8, ledger.available(sku));
    }

    /**
     * Fails if releasing a reservation leaks stock. A confirm that fails after
     * reserving must put the units back, or the SKU slowly becomes unsellable.
     */
    @Test
    void aReleasedReservationReturnsItsStock() {
        long sku = 880000L + System.nanoTime() % 100000;
        ledger.stockIn(sku, 3, "seed", "seed-" + sku);
        long reservation = inventory.reserve("buyer-c", sku, 2, "op-1");

        inventory.release(reservation);

        assertEquals(3, ledger.available(sku));
    }

    /**
     * Fails if a confirmed order cannot be refunded. The after-sale budget is
     * what the refund reservation is taken against, and nothing else in the
     * production path writes it: without this the buyer's first after-sale on
     * any order is refused with "no budget for 1 more units".
     *
     * <p>It commits with the order, not after it: a checkout whose lines have
     * no budget is an order that can never be refunded, and one the buyer has
     * already paid for.
     */
    @Test
    void aConfirmedCheckoutGivesEveryLineItsAfterSaleBudget() throws Exception {
        String subject = "buyer-" + System.nanoTime();
        Checkout written = checkouts.save(sampleCheckout(), subject, "confirm-budget", 4L,
                new ShippingSelection("flat", 800L));

        for (OrderLine line : written.lines()) {
            assertEquals(line.quantity(), budgetQuantity(line.lineId()),
                    "line " + line.lineId() + " has no after-sale budget");
            assertEquals(line.allocatedCents(), budgetPaidCents(line.lineId()),
                    "line " + line.lineId() + " has the wrong paid amount");
        }
    }

    private static int budgetQuantity(long lineId) throws SQLException {
        return budgetColumn(lineId, "line_quantity");
    }

    private static long budgetPaidCents(long lineId) throws SQLException {
        return budgetColumn(lineId, "line_paid_cents");
    }

    private static int budgetColumn(long lineId, String column) throws SQLException {
        try (Connection connection = open(); Statement statement = connection.createStatement();
                var rs = statement.executeQuery(
                        "SELECT " + column + " FROM after_sale_budget WHERE line_id = " + lineId)) {
            if (!rs.next()) {
                throw new AssertionError("no after_sale_budget row for line " + lineId);
            }
            return rs.getInt(1);
        }
    }

    // ---- fixtures ----

    /**
     * A two-shop checkout with fresh ids.
     *
     * <p>The ids come from the sequence, exactly as confirm allocates them: the
     * reservations it already made name those ids, so the fixture must not
     * borrow fixed ones that another test's rows may hold.
     */
    private static Checkout sampleCheckout() {
        long checkoutId = checkouts.nextId();
        long lineA = checkouts.nextId();
        long lineB = checkouts.nextId();
        List<OrderLine> lines = List.of(
                new OrderLine(lineA, 41L, 41L, 7L, 2L, 1990L, 3980L, null, 0L),
                new OrderLine(lineB, 51L, 51L, 9L, 1L, 500L, 500L, null, 0L));
        // Every id comes from the sequence. Deriving one from the checkout
        // (checkoutId * 100 + shop) looks isolated and is not: a later checkout
        // whose id is 100 higher derives the same merchant order id, and the
        // insert collides with a row another test already wrote.
        List<MerchantOrder> merchants = List.of(
                new MerchantOrder(checkouts.nextId(), 7L, 3980L, List.of(lineA)),
                new MerchantOrder(checkouts.nextId(), 9L, 500L, List.of(lineB)));
        List<FulfillmentGroup> groups = List.of(
                new FulfillmentGroup(checkouts.nextId(), "PHYSICAL", List.of(lineA)),
                new FulfillmentGroup(checkouts.nextId(), "PHYSICAL", List.of(lineB)));
        return new Checkout(checkoutId, 4480L, 0L, 4L, "PENDING_PAYMENT", lines, merchants, groups);
    }

    private static long seedProduct(String status, boolean ai, String planRef, String kind)
            throws SQLException {
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("USE commerce");
            statement.execute("INSERT INTO product (shop_id, name, spec, ai_product,"
                    + " entitlement_plan_ref, entitlement_kind, status, version) VALUES (7, '保温杯',"
                    + " '500ml', " + (ai ? 1 : 0) + ", "
                    + (planRef == null ? "NULL" : "'" + planRef + "'") + ", '" + kind + "', '"
                    + status + "', 1)");
            try (var keys = statement.executeQuery("SELECT LAST_INSERT_ID()")) {
                keys.next();
                return keys.getLong(1);
            }
        }
    }

    private static void seedPrice(long skuId, long version, long priceCents) throws SQLException {
        try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
            statement.execute("USE commerce");
            statement.execute("INSERT INTO sku_price (sku_id, version, price_cents) VALUES ("
                    + skuId + ", " + version + ", " + priceCents + ")");
        }
    }

    private static void applyAsRoot(String schema, String resource) throws Exception {
        for (String sql : MigrationSql.statements(resource)) {
            try (Connection connection = openAsRoot(); Statement statement = connection.createStatement()) {
                statement.execute("USE " + schema);
                statement.execute(sql);
            }
        }
    }

    private static void apply(String schema, String resource) throws Exception {
        for (String sql : MigrationSql.statements(resource)) {
            try (Connection connection = open(); Statement statement = connection.createStatement()) {
                statement.execute("USE " + schema);
                statement.execute(sql);
            }
        }
    }

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    /** The container's administrator, for creating a second schema and its grant. */
    private static Connection openAsRoot() throws SQLException {
        String url = "jdbc:mysql://" + MYSQL.getHost() + ":" + MYSQL.getMappedPort(3306) + "/";
        return DriverManager.getConnection(url, "root", MYSQL.getPassword());
    }
}
