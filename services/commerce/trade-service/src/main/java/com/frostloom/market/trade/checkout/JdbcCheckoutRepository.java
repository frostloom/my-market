package com.frostloom.market.trade.checkout;

import com.frostloom.market.trade.order.Checkout;
import com.frostloom.market.trade.order.ShippingAddress;
import java.sql.Statement;
import java.sql.Timestamp;
import java.util.List;
import java.util.Optional;
import javax.sql.DataSource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DataSourceTransactionManager;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.jdbc.support.GeneratedKeyHolder;
import org.springframework.jdbc.support.KeyHolder;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * JDBC persistence for previews and confirmed checkouts.
 *
 * <p>The confirm writes one aggregate: the checkout, its merchant orders, its
 * lines, its fulfilment groups and the group-to-line links. They commit
 * together because they are read together — a payment that finds a checkout
 * without its groups can never schedule, and a group without its lines ships
 * nothing.
 *
 * <p>Ids come from {@code checkout_id_seq}, never from {@code MAX(id) + 1}:
 * two concurrent confirms must not derive the same id, and a preview id must
 * not be reused after the preview row is deleted.
 *
 * <p>A preview is stored as a JSON payload plus the columns confirm compares
 * against. The payload is the whole snapshot, so a confirm on another instance
 * sees exactly what the buyer saw.
 */
public final class JdbcCheckoutRepository implements CheckoutRepository, AutoCloseable {

    private final JdbcTemplate jdbc;
    private final TransactionTemplate transaction;
    private final CheckoutPayloadCodec codec = new CheckoutPayloadCodec();

    public JdbcCheckoutRepository(String url, String username, String password) {
        this(dataSource(url, username, password));
    }

    public JdbcCheckoutRepository(DataSource dataSource) {
        this.jdbc = new JdbcTemplate(dataSource);
        PlatformTransactionManager manager = new DataSourceTransactionManager(dataSource);
        this.transaction = new TransactionTemplate(manager);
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
     * Takes the next id from the sequence.
     *
     * <p>The key is read from the insert's own statement rather than a
     * following {@code SELECT LAST_INSERT_ID()}: on a pooled template the two
     * can run on different connections, and the second one answers for a
     * connection that inserted nothing.
     */
    @Override
    public long nextId() {
        KeyHolder keys = new GeneratedKeyHolder();
        jdbc.update(connection -> connection.prepareStatement(
                "INSERT INTO checkout_id_seq () VALUES ()", Statement.RETURN_GENERATED_KEYS), keys);
        Number id = keys.getKey();
        if (id == null) {
            throw new IllegalStateException("the sequence handed out no id");
        }
        return id.longValue();
    }

    // ---- previews ----

    @Override
    public void savePreview(long previewId, PreviewSnapshot snapshot) {
        jdbc.update("INSERT INTO checkout_preview (id, subject_id, cart_version, hash,"
                        + " payload_json, expires_at) VALUES (?, ?, ?, ?, ?, ?)",
                previewId, snapshot.subjectId(), snapshot.cartVersion(), snapshot.hash(),
                codec.encodePreview(snapshot), Timestamp.from(snapshot.expiresAt()));
    }

    @Override
    public Optional<PreviewSnapshot> findPreview(long previewId) {
        List<String> rows = jdbc.query(
                "SELECT payload_json FROM checkout_preview WHERE id = ?",
                (rs, rowNum) -> rs.getString(1), previewId);
        return rows.stream().findFirst().map(codec::decodePreview);
    }

    @Override
    public boolean consumePreview(long previewId, String subjectId) {
        return jdbc.update("UPDATE checkout_preview SET consumed_at = CURRENT_TIMESTAMP"
                + " WHERE id = ? AND subject_id = ? AND consumed_at IS NULL",
                previewId, subjectId) == 1;
    }

    // ---- the checkout ----

    @Override
    public Optional<Checkout> findByIdemKey(String subjectId, String idemKey) {
        List<Long> ids = jdbc.query(
                "SELECT id FROM checkout WHERE subject_id = ? AND idem_key = ?",
                (rs, rowNum) -> rs.getLong(1), subjectId, idemKey);
        return ids.stream().findFirst().map(this::read);
    }

    /** Reads the whole aggregate back from its tables, not from a stored blob. */
    private Checkout read(long checkoutId) {
        long payable = jdbc.queryForObject(
                "SELECT payable_cents FROM checkout WHERE id = ?", Long.class, checkoutId);
        long discount = jdbc.queryForObject(
                "SELECT discount_cents FROM checkout WHERE id = ?", Long.class, checkoutId);
        long quoteVersion = jdbc.queryForObject(
                "SELECT quote_version FROM checkout WHERE id = ?", Long.class, checkoutId);
        String status = jdbc.queryForObject(
                "SELECT status FROM checkout WHERE id = ?", String.class, checkoutId);
        List<ShippingAddress> addresses = jdbc.query(
                "SELECT shipping_address_id, shipping_recipient, shipping_phone,"
                        + " shipping_province, shipping_city, shipping_district,"
                        + " shipping_detail, shipping_label FROM checkout WHERE id = ?",
                (rs, rowNum) -> {
                    if (rs.getObject("shipping_address_id") == null) {
                        return null;
                    }
                    return new ShippingAddress(rs.getLong("shipping_address_id"),
                            rs.getString("shipping_recipient"), rs.getString("shipping_phone"),
                            rs.getString("shipping_province"), rs.getString("shipping_city"),
                            rs.getString("shipping_district"), rs.getString("shipping_detail"),
                            rs.getString("shipping_label"));
                }, checkoutId);
        ShippingAddress shippingAddress = addresses.stream().filter(java.util.Objects::nonNull)
                .findFirst().orElse(null);
        List<com.frostloom.market.trade.order.OrderLine> lines = jdbc.query(
                "SELECT id, sku_id, product_id, shop_id, quantity, unit_price_cents,"
                        + " allocated_cents, entitlement_plan_ref, beneficiary_workspace_id"
                        + " FROM order_line WHERE checkout_id = ? ORDER BY id",
                (rs, rowNum) -> new com.frostloom.market.trade.order.OrderLine(rs.getLong("id"),
                        rs.getLong("sku_id"), rs.getLong("product_id"), rs.getLong("shop_id"),
                        rs.getLong("quantity"), rs.getLong("unit_price_cents"),
                        rs.getLong("allocated_cents"), rs.getString("entitlement_plan_ref"),
                        rs.getObject("beneficiary_workspace_id") == null ? 0L
                                : rs.getLong("beneficiary_workspace_id")),
                checkoutId);
        List<com.frostloom.market.trade.order.MerchantOrder> merchants = jdbc.query(
                "SELECT o.id, o.shop_id, o.payable_cents, l.id AS line_id"
                        + " FROM merchant_order o"
                        + " LEFT JOIN order_line l ON l.merchant_order_id = o.id"
                        + " WHERE o.checkout_id = ? ORDER BY o.id, l.id",
                rs -> {
                    java.util.LinkedHashMap<Long, java.util.List<Long>> linesByOrder =
                            new java.util.LinkedHashMap<>();
                    java.util.LinkedHashMap<Long, long[]> heads = new java.util.LinkedHashMap<>();
                    while (rs.next()) {
                        long id = rs.getLong("id");
                        heads.putIfAbsent(id, new long[] {rs.getLong("shop_id"),
                                rs.getLong("payable_cents")});
                        linesByOrder.computeIfAbsent(id, k -> new java.util.ArrayList<>())
                                .add(rs.getLong("line_id"));
                    }
                    return heads.entrySet().stream()
                            .map(entry -> new com.frostloom.market.trade.order.MerchantOrder(
                                    entry.getKey(), entry.getValue()[0], entry.getValue()[1],
                                    linesByOrder.get(entry.getKey())))
                            .toList();
                },
                checkoutId);
        List<com.frostloom.market.trade.order.FulfillmentGroup> groups = jdbc.query(
                "SELECT g.id, g.kind, gl.line_id FROM fulfillment_group g"
                        + " LEFT JOIN fulfillment_group_line gl ON gl.group_id = g.id"
                        + " WHERE g.checkout_id = ? ORDER BY g.id, gl.line_id",
                rs -> {
                    java.util.LinkedHashMap<Long, String> kinds = new java.util.LinkedHashMap<>();
                    java.util.LinkedHashMap<Long, java.util.List<Long>> linesByGroup =
                            new java.util.LinkedHashMap<>();
                    while (rs.next()) {
                        long id = rs.getLong("id");
                        kinds.putIfAbsent(id, rs.getString("kind"));
                        linesByGroup.computeIfAbsent(id, k -> new java.util.ArrayList<>())
                                .add(rs.getLong("line_id"));
                    }
                    return kinds.entrySet().stream()
                            .map(entry -> new com.frostloom.market.trade.order.FulfillmentGroup(
                                    entry.getKey(), entry.getValue(), linesByGroup.get(entry.getKey())))
                            .toList();
                },
                checkoutId);
        return new Checkout(checkoutId, payable, discount, quoteVersion, status, lines, merchants,
                groups, shippingAddress);
    }

    /**
     * Writes the aggregate in one transaction.
     *
     * <p>The checkout id the caller chose is written as-is: it came from
     * {@link #nextId()} and the reservation keys already name it, so letting
     * the database assign a different one would break the retry's idempotency.
     *
     * <p>A retried confirm loses at the unique key on {@code (subject_id,
     * idem_key)} and returns the checkout already stored rather than writing a
     * second one.
     */
    @Override
    public Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
            ShippingSelection shipping) {
        return save(checkout, subjectId, idemKey, quoteVersion, shipping, java.util.Map.of());
    }

    @Override
    public Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
            ShippingSelection shipping, java.util.Map<Long, Long> reservationByLine) {
        return save(checkout, subjectId, idemKey, quoteVersion, shipping, reservationByLine,
                checkout.discountCents(), java.util.List.of());
    }

    @Override
    public Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
            ShippingSelection shipping, java.util.Map<Long, Long> reservationByLine,
            long discountCents, java.util.List<Long> couponIds) {
        return save(checkout, subjectId, idemKey, quoteVersion, shipping, reservationByLine,
                discountCents, couponIds, null);
    }

    @Override
    public Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
            ShippingSelection shipping, java.util.Map<Long, Long> reservationByLine,
            long discountCents, java.util.List<Long> couponIds, ShippingAddress shippingAddress) {
        return save(checkout, subjectId, idemKey, quoteVersion, shipping, reservationByLine,
                discountCents, couponIds, shippingAddress, java.util.Map.of());
    }

    @Override
    public Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
            ShippingSelection shipping, java.util.Map<Long, Long> reservationByLine,
            long discountCents, java.util.List<Long> couponIds, ShippingAddress shippingAddress,
            java.util.Map<Long, Boolean> couponCompensationRules) {
        try {
            return transaction.execute(status -> {
                jdbc.update("INSERT INTO checkout (id, subject_id, idem_key, payable_cents,"
                                + " shipping_method, shipping_fee_cents, status, quote_version,"
                                + " discount_cents, shipping_address_id, shipping_recipient,"
                                + " shipping_phone, shipping_province, shipping_city,"
                                + " shipping_district, shipping_detail, shipping_label)"
                                + " VALUES (?, ?, ?, ?, ?, ?, 'PENDING_PAYMENT', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                        checkout.checkoutId(), subjectId, idemKey, checkout.payableCents(),
                        shipping.method(), shipping.feeCents(), quoteVersion, discountCents,
                        shippingAddress == null ? null : shippingAddress.addressId(),
                        shippingAddress == null ? null : shippingAddress.recipient(),
                        shippingAddress == null ? null : shippingAddress.phone(),
                        shippingAddress == null ? null : shippingAddress.province(),
                        shippingAddress == null ? null : shippingAddress.city(),
                        shippingAddress == null ? null : shippingAddress.district(),
                        shippingAddress == null ? null : shippingAddress.detail(),
                        shippingAddress == null ? null : shippingAddress.label());
                for (long couponId : couponIds) {
                    // The checkout remembers which coupons paid for it and the
                    // rule frozen at confirm, so a refund can decide whether to
                    // compensate and a dispute can be read without joining
                    // another authority's tables.
                    jdbc.update("INSERT INTO checkout_coupon (checkout_id, coupon_id, compensable)"
                            + " VALUES (?, ?, ?)", checkout.checkoutId(), couponId,
                            couponCompensationRules.getOrDefault(couponId, false));
                }
                for (com.frostloom.market.trade.order.MerchantOrder order : checkout.merchantOrders()) {
                    jdbc.update("INSERT INTO merchant_order (id, checkout_id, shop_id, payable_cents,"
                                    + " status) VALUES (?, ?, ?, ?, 'PENDING_PAYMENT')",
                            order.merchantOrderId(), checkout.checkoutId(), order.shopId(),
                            order.payableCents());
                }
                java.util.Map<Long, Long> merchantOfShop = new java.util.HashMap<>();
                for (com.frostloom.market.trade.order.MerchantOrder order : checkout.merchantOrders()) {
                    merchantOfShop.put(order.shopId(), order.merchantOrderId());
                }
                for (com.frostloom.market.trade.order.OrderLine line : checkout.lines()) {
                    Long merchantOrder = merchantOfShop.get(line.shopId());
                    if (merchantOrder == null) {
                        throw new IllegalStateException("line " + line.lineId()
                                + " belongs to shop " + line.shopId() + ", which has no merchant order");
                    }
                    jdbc.update("INSERT INTO order_line (id, checkout_id, merchant_order_id, sku_id,"
                                    + " product_id, shop_id, quantity, unit_price_cents, allocated_cents,"
                                    + " entitlement_plan_ref, beneficiary_workspace_id)"
                                    + " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                            line.lineId(), checkout.checkoutId(), merchantOrder, line.skuId(),
                            line.productId(), line.shopId(), line.quantity(), line.unitPriceCents(),
                            line.allocatedCents(), line.entitlementPlanRef(),
                            line.beneficiaryWorkspaceId() == 0L ? null
                                    : line.beneficiaryWorkspaceId());
                    // The after-sale budget is the line's refundable capacity.
                    // It is written here, with the line, because an order whose
                    // lines have no budget is one the buyer can never refund —
                    // and the buyer has already paid by the time that shows.
                    jdbc.update("INSERT INTO after_sale_budget (line_id, line_quantity,"
                                    + " line_paid_cents) VALUES (?, ?, ?)"
                                    + " ON DUPLICATE KEY UPDATE line_quantity = VALUES(line_quantity),"
                                    + " line_paid_cents = VALUES(line_paid_cents)",
                            line.lineId(), line.quantity(), line.allocatedCents());
                }
                for (com.frostloom.market.trade.order.FulfillmentGroup group
                        : checkout.fulfillmentGroups()) {
                    jdbc.update("INSERT INTO fulfillment_group (id, checkout_id, kind)"
                            + " VALUES (?, ?, ?)", group.groupId(), checkout.checkoutId(), group.kind());
                    for (long lineId : group.lineIds()) {
                        jdbc.update("INSERT INTO fulfillment_group_line (group_id, line_id)"
                                + " VALUES (?, ?)", group.groupId(), lineId);
                    }
                }
                for (java.util.Map.Entry<Long, Long> entry : reservationByLine.entrySet()) {
                    jdbc.update("INSERT INTO checkout_reservation (checkout_id, line_id,"
                                    + " reservation_id) VALUES (?, ?, ?)",
                            checkout.checkoutId(), entry.getKey(), entry.getValue());
                }
                return checkout;
            });
        } catch (org.springframework.dao.DuplicateKeyException replayed) {
            return findByIdemKey(subjectId, idemKey)
                    .orElseThrow(() -> new IllegalStateException(
                            "a duplicate checkout key with no stored checkout", replayed));
        }
    }
}
