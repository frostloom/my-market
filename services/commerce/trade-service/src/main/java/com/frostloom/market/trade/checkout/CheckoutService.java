package com.frostloom.market.trade.checkout;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.trade.analytics.TradeFactRecorder;
import com.frostloom.market.trade.inventory.InsufficientStockException;
import com.frostloom.market.trade.order.Checkout;
import com.frostloom.market.trade.order.FulfillmentGroup;
import com.frostloom.market.trade.order.MerchantOrder;
import com.frostloom.market.trade.order.OrderLine;
import com.frostloom.market.trade.order.ShippingAddress;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Optional;
import java.util.function.Supplier;

/**
 * Cross-merchant checkout.
 *
 * <p>Preview freezes what the buyer saw; confirm re-reads the live offers,
 * refuses if anything moved, and then writes the checkout, its reservations and
 * the payment-due task together.
 *
 * <p>The shipping fee is spread over the lines by goods value, with the integer
 * remainder handed out one fen at a time in line order, so the line allocations
 * always sum to exactly the payable amount (see {@link Allocator}). A cart with
 * only AI entitlement lines has nothing to ship and carries no shipping fee.
 *
 * <p>A coupon discount is never computed here. The coupon ledger is Commerce
 * Core's authority, and this service asks it what the coupons are worth and
 * then asks it to lock them for the order. The discount is spread across the
 * lines by the same allocator as the shipping, so every line's allocation still
 * sums to what the buyer pays — which is what a refund reads.
 */
public final class CheckoutService {

    private static final Duration PREVIEW_TTL = Duration.ofMinutes(15);

    private final CartRepository carts;
    private final OfferReader offers;
    private final CheckoutRepository checkouts;
    private final InventoryPort inventory;
    private final OutboxPort outbox;
    private final Clock clock;
    private final BeneficiaryWorkspacePort workspaces;
    private final CouponPort coupons;
    private final TradeFactRecorder facts;
    private final CheckoutTransactions transactions;
    private final ShippingAddressReader addresses;

    /** Runs the confirm's writes in one transaction. */
    @FunctionalInterface
    public interface CheckoutTransactions {
        <T> T inTransaction(Supplier<T> body);

        static CheckoutTransactions direct() {
            return new CheckoutTransactions() {
                @Override
                public <T> T inTransaction(Supplier<T> body) {
                    return body.get();
                }
            };
        }
    }

    /**
     * A checkout that accepts no coupons.
     *
     * <p>Used by deployments with no coupon ledger wired: a coupon id in the
     * request is refused rather than silently ignored, because a buyer who
     * named a coupon and was charged full price has been misled.
     */
    public CheckoutService(CartRepository carts, OfferReader offers, CheckoutRepository checkouts,
            InventoryPort inventory, OutboxPort outbox, Clock clock,
            BeneficiaryWorkspacePort workspaces) {
        this(carts, offers, checkouts, inventory, outbox, clock, workspaces, CouponPort.none());
    }

    public CheckoutService(CartRepository carts, OfferReader offers, CheckoutRepository checkouts,
            InventoryPort inventory, OutboxPort outbox, Clock clock,
            BeneficiaryWorkspacePort workspaces, CouponPort coupons) {
        this(carts, offers, checkouts, inventory, outbox, clock, workspaces, coupons,
                TradeFactRecorder.none(), CheckoutTransactions.direct());
    }

    public CheckoutService(CartRepository carts, OfferReader offers, CheckoutRepository checkouts,
            InventoryPort inventory, OutboxPort outbox, Clock clock,
            BeneficiaryWorkspacePort workspaces, CouponPort coupons, TradeFactRecorder facts,
            CheckoutTransactions transactions) {
        this(carts, offers, checkouts, inventory, outbox, clock, workspaces, coupons, facts,
                transactions, ShippingAddressReader.none());
    }

    public CheckoutService(CartRepository carts, OfferReader offers, CheckoutRepository checkouts,
            InventoryPort inventory, OutboxPort outbox, Clock clock,
            BeneficiaryWorkspacePort workspaces, CouponPort coupons, TradeFactRecorder facts,
            CheckoutTransactions transactions, ShippingAddressReader addresses) {
        this.carts = carts;
        this.offers = offers;
        this.checkouts = checkouts;
        this.inventory = inventory;
        this.outbox = outbox;
        this.clock = clock;
        this.workspaces = workspaces;
        this.coupons = coupons;
        this.facts = facts;
        this.transactions = transactions;
        this.addresses = addresses;
    }

    /**
     * Builds the preview for the cart as it stands.
     *
     * <p>When the caller names a cart version, it must still be the cart's; a
     * client that does not (a fresh page has not read the version yet) gets
     * the current one, which the confirm then binds to.
     */
    public CheckoutPreview preview(String subjectId, Long cartVersion, ShippingSelection shipping) {
        return preview(subjectId, cartVersion, shipping, null);
    }

    /**
     * Builds the preview with an explicit beneficiary workspace when the buyer
     * selected one. The workspace is checked against Billing and frozen into the
     * preview lines and hash, so confirm verifies the same target.
     */
    public CheckoutPreview preview(String subjectId, Long cartVersion, ShippingSelection shipping,
            Long beneficiaryWorkspaceId) {
        return preview(subjectId, cartVersion, shipping, beneficiaryWorkspaceId, null);
    }

    /** Builds the preview with an optional shipping address from the address book. */
    public CheckoutPreview preview(String subjectId, Long cartVersion, ShippingSelection shipping,
            Long beneficiaryWorkspaceId, Long addressId) {
        long current = carts.versionFor(subjectId);
        if (cartVersion != null && cartVersion != current) {
            throw new PreviewStaleException("the cart changed");
        }
        ShippingAddress address = resolveAddress(subjectId, addressId);
        return buildPreview(subjectId, current, shipping, List.of(), beneficiaryWorkspaceId,
                address);
    }

    /**
     * Builds the preview with the buyer's coupons applied.
     *
     * <p>The coupons are quoted, not trusted: the ledger says what they are
     * worth to this subject, and the preview shows that. Nothing is locked here
     * — a preview is a look, not a reservation — so confirm quotes again and
     * refuses if the discount moved, exactly as it does for a price.
     */
    public CheckoutPreview previewWithCoupons(String subjectId, Long cartVersion,
            List<Long> couponIds, ShippingSelection shipping, String couponOperationId) {
        return previewWithCoupons(subjectId, cartVersion, couponIds, shipping, couponOperationId,
                null);
    }

    public CheckoutPreview previewWithCoupons(String subjectId, Long cartVersion,
            List<Long> couponIds, ShippingSelection shipping, String couponOperationId,
            Long beneficiaryWorkspaceId) {
        return previewWithCoupons(subjectId, cartVersion, couponIds, shipping, couponOperationId,
                beneficiaryWorkspaceId, null);
    }

    public CheckoutPreview previewWithCoupons(String subjectId, Long cartVersion,
            List<Long> couponIds, ShippingSelection shipping, String couponOperationId,
            Long beneficiaryWorkspaceId, Long addressId) {
        long current = carts.versionFor(subjectId);
        if (cartVersion != null && cartVersion != current) {
            throw new PreviewStaleException("the cart changed");
        }
        ShippingAddress address = resolveAddress(subjectId, addressId);
        return buildPreview(subjectId, current, shipping, couponIds, beneficiaryWorkspaceId,
                address);
    }

    public Checkout confirm(String subjectId, long previewId, String previewHash, String idemKey) {
        if (idemKey == null || idemKey.isBlank()) {
            throw new IllegalArgumentException("a checkout confirm needs an idempotency key");
        }
        if (previewHash == null || previewHash.isBlank()) {
            throw new IllegalArgumentException("a checkout confirm needs a preview hash");
        }
        Optional<Checkout> existing = checkouts.findByIdemKey(subjectId, idemKey);
        if (existing.isPresent()) {
            return existing.get();
        }
        PreviewSnapshot snapshot = checkouts.findPreview(previewId)
                .filter(s -> s.subjectId().equals(subjectId))
                .orElse(null);
        if (snapshot == null) {
            throw new ForbiddenException("preview " + previewId + " does not belong to " + subjectId);
        }
        if (clock.instant().isAfter(snapshot.expiresAt())) {
            throw new PreviewStaleException("preview " + previewId + " expired");
        }
        if (carts.versionFor(subjectId) != snapshot.cartVersion()) {
            throw new PreviewStaleException("the cart changed since the preview was taken");
        }
        // Re-quote the coupons against the same ledger the preview asked. A
        // coupon that was used or expired in the meantime changes the total,
        // and charging the previewed total would hand out a discount the ledger
        // no longer backs.
        Long frozenWorkspace = snapshot.lines().stream()
                .filter(line -> line.entitlementKind() != EntitlementKind.NONE)
                .map(PreviewLine::beneficiaryWorkspaceId)
                .filter(id -> id > 0)
                .findFirst()
                .orElse(null);
        CheckoutPreview live = buildPreview(subjectId, snapshot.cartVersion(), snapshot.shipping(),
                snapshot.couponIds(), frozenWorkspace, snapshot.shippingAddress());
        if (!live.hash().equals(previewHash)) {
            throw new PreviewStaleException("the offer changed since the preview was taken");
        }

        List<Long> reserved = new ArrayList<>();
        java.util.Map<Long, Long> reservationByLine = new java.util.LinkedHashMap<>();
        long checkoutId = checkouts.nextId();
        boolean couponsLocked = false;
        try {
            List<OrderLine> lines = new ArrayList<>();
            for (PreviewLine line : live.lines()) {
                long reservation = inventory.reserve(subjectId, line.skuId(), line.quantity(),
                        idemKey + ":" + line.lineId());
                reserved.add(reservation);
                reservationByLine.put(line.lineId(), reservation);
                lines.add(new OrderLine(line.lineId(), line.skuId(), line.productId(), line.shopId(),
                        line.quantity(), line.unitPriceCents(), line.allocatedCents(),
                        snapshot.planRefs().get(line.skuId()), line.beneficiaryWorkspaceId()));
            }
            Map<Long, Boolean> couponCompensationRules = Map.of();
            if (!live.couponIds().isEmpty()) {
                // Locked before the order is written: the ledger's conditional
                // update is what stops one coupon paying for two orders. The
                // lock names this checkout, so a failure below releases exactly
                // these coupons.
                coupons.reserve(subjectId, checkoutId, live.couponIds(), idemKey);
                couponsLocked = true;
                // Freeze the ledger's current compensation rule with the order.
                couponCompensationRules = new LinkedHashMap<>();
                for (CouponPort.CompensationRule rule
                        : coupons.compensationRules(subjectId, live.couponIds())) {
                    couponCompensationRules.put(rule.couponId(), rule.fullRefundReplacement());
                }
            }
            final Map<Long, Boolean> frozenRules = couponCompensationRules;
            Checkout checkout = new Checkout(checkoutId, live.payableCents(), live.discountCents(),
                    snapshot.quoteVersion(), "PENDING_PAYMENT", lines, merchantOrders(live),
                    fulfillmentGroups(live), snapshot.shippingAddress());
            // Saved before the event is enqueued: an event that points at a
            // checkout which failed to save is a durable intent nothing can act on.
            // The holds are written with the checkout: payment runs from the
            // provider's callback and never saw the confirm's key, so these
            // rows are how it finds the holds to commit (or, on close, to
            // release).
            return transactions.inTransaction(() -> {
                if (!checkouts.consumePreview(previewId, subjectId)) {
                    throw new PreviewStaleException("preview " + previewId + " was already confirmed");
                }
                Checkout stored = checkouts.save(checkout, subjectId, idemKey,
                        snapshot.quoteVersion(), snapshot.shipping(), reservationByLine,
                        live.discountCents(), live.couponIds(), snapshot.shippingAddress(),
                        frozenRules);
                Instant confirmedAt = clock.instant();
                facts.checkoutConfirmed(stored, subjectId, confirmedAt,
                        confirmedAt.plus(Duration.ofMinutes(15)));
                outbox.enqueue("PAYMENT_DUE", checkoutId, "checkout:" + checkoutId);
                return stored;
            });
        } catch (RuntimeException failure) {
            for (long reservation : reserved) {
                inventory.release(reservation);
            }
            if (couponsLocked) {
                // The order was not written, so the coupons must be spendable
                // again; a lock that outlives its checkout takes them out of
                // circulation for good.
                coupons.release(checkoutId, idemKey);
            }
            throw failure;
        }
    }

    private static List<Long> normalizeCouponIds(List<Long> couponIds) {
        if (couponIds == null || couponIds.isEmpty()) {
            return List.of();
        }
        java.util.LinkedHashSet<Long> unique = new java.util.LinkedHashSet<>();
        for (Long couponId : couponIds) {
            if (couponId == null) {
                throw new IllegalArgumentException("coupon id is required");
            }
            if (couponId <= 0) {
                throw new IllegalArgumentException("coupon id must be positive");
            }
            unique.add(couponId);
        }
        return List.copyOf(unique);
    }

    private ShippingAddress resolveAddress(String subjectId, Long addressId) {
        if (addressId == null) {
            return null;
        }
        if (addressId <= 0) {
            throw new IllegalArgumentException("addressId must be positive");
        }
        return addresses.find(subjectId, addressId).orElseThrow(() ->
                new NoSuchElementException("shipping address " + addressId
                        + " does not belong to " + subjectId));
    }

    private CheckoutPreview buildPreview(String subjectId, long cartVersion, ShippingSelection shipping,
            List<Long> couponIds, Long beneficiaryWorkspaceId, ShippingAddress shippingAddress) {
        if (beneficiaryWorkspaceId != null && beneficiaryWorkspaceId <= 0) {
            throw new IllegalArgumentException("beneficiaryWorkspaceId must be positive");
        }
        couponIds = normalizeCouponIds(couponIds);
        List<CartLine> cartLines = carts.linesFor(subjectId);
        if (cartLines.isEmpty()) {
            throw new IllegalArgumentException("the cart is empty");
        }
        long goods = 0;
        List<SellableOfferSnapshot> resolved = new ArrayList<>();
        long[] goodsPerLine = new long[cartLines.size()];
        for (int i = 0; i < cartLines.size(); i++) {
            CartLine cartLine = cartLines.get(i);
            SellableOfferSnapshot offer = offers.offerFor(cartLine.skuId())
                    .orElseThrow(() -> new PreviewStaleException(
                            "sku " + cartLine.skuId() + " is no longer sellable"));
            resolved.add(offer);
            goodsPerLine[i] = offer.priceCents() * cartLine.quantity();
            goods += goodsPerLine[i];
        }
        // A pure AI cart has nothing to ship, so it carries no shipping fee. A
        // cart with any physical line keeps the platform's selection (normally
        // the flat rate) for the whole order.
        boolean hasPhysical = resolved.stream()
                .anyMatch(offer -> offer.entitlementKind() == EntitlementKind.NONE);
        ShippingSelection effectiveShipping = hasPhysical ? shipping : ShippingRate.digital();
        long discount = couponIds.isEmpty() ? 0L : Math.min(coupons.quote(subjectId, couponIds), goods);
        long[] allocated = Allocator.allocate(goodsPerLine, effectiveShipping.feeCents(), discount);
        List<PreviewLine> lines = new ArrayList<>();
        Map<Long, String> planRefs = new LinkedHashMap<>();
        Long resolvedWorkspace = null;
        for (int i = 0; i < cartLines.size(); i++) {
            CartLine cartLine = cartLines.get(i);
            SellableOfferSnapshot offer = resolved.get(i);
            long shopId = offers.sellable(offer.productId())
                    .map(OfferReader.CatalogueEntry::shopId)
                    .filter(id -> id > 0)
                    .orElse(cartLine.shopId());
            long beneficiary = 0L;
            if (offer.entitlementKind() != EntitlementKind.NONE) {
                if (resolvedWorkspace == null) {
                    resolvedWorkspace = requireWorkspace(subjectId, beneficiaryWorkspaceId);
                }
                beneficiary = resolvedWorkspace;
            }
            lines.add(new PreviewLine(checkouts.nextId(), cartLine.skuId(), cartLine.productId(),
                    shopId,
                    cartLine.quantity(), offer.priceCents(), allocated[i], offer.entitlementPlanRef(),
                    offer.entitlementKind(), beneficiary));
            planRefs.put(cartLine.skuId(), offer.entitlementPlanRef());
        }
        long payable = goods + effectiveShipping.feeCents() - discount;
        long previewId = checkouts.nextId();
        String hash = hash(lines, effectiveShipping, couponIds, discount);
        Instant expiresAt = clock.instant().plus(PREVIEW_TTL);
        List<PreviewMerchantOrder> merchantOrders = previewMerchantOrders(lines);
        checkouts.savePreview(previewId, new PreviewSnapshot(subjectId, cartVersion, hash, cartVersion,
                effectiveShipping, expiresAt, planRefs, lines, merchantOrders, discount, couponIds,
                shippingAddress));
        return new CheckoutPreview(previewId, hash, payable, discount, couponIds, lines, merchantOrders,
                expiresAt, shippingAddress);
    }

    private static List<PreviewMerchantOrder> previewMerchantOrders(List<PreviewLine> lines) {
        List<PreviewMerchantOrder> orders = new ArrayList<>();
        for (Map.Entry<Long, List<PreviewLine>> entry : byShop(lines).entrySet()) {
            long payable = entry.getValue().stream().mapToLong(PreviewLine::allocatedCents).sum();
            orders.add(new PreviewMerchantOrder(entry.getKey(), payable,
                    entry.getValue().stream().map(PreviewLine::lineId).toList()));
        }
        return orders;
    }

    /**
     * One merchant order per shop, with ids allocated from the sequence.
     *
     * <p>The ids are never derived from the checkout or the shop: those two
     * numbers are small and repeat, and a derived id would collide with another
     * checkout's row in a table that is shared by all of them.
     */
    private List<MerchantOrder> merchantOrders(CheckoutPreview preview) {
        List<MerchantOrder> orders = new ArrayList<>();
        for (Map.Entry<Long, List<PreviewLine>> entry : byShop(preview.lines()).entrySet()) {
            long payable = entry.getValue().stream().mapToLong(PreviewLine::allocatedCents).sum();
            orders.add(new MerchantOrder(checkouts.nextId(), entry.getKey(), payable,
                    entry.getValue().stream().map(PreviewLine::lineId).toList()));
        }
        return orders;
    }

    private static Map<Long, List<PreviewLine>> byShop(List<PreviewLine> lines) {
        Map<Long, List<PreviewLine>> byShop = new LinkedHashMap<>();
        for (PreviewLine line : lines) {
            byShop.computeIfAbsent(line.shopId(), k -> new ArrayList<>()).add(line);
        }
        return byShop;
    }

    /**
     * Splits the checkout by how each line is delivered.
     *
     * <p>The offer's entitlement kind decides, not the presence of a plan
     * reference: a monthly subscription and a one-off top-up both name a plan,
     * but one is activated and the other is credited. A physical line is
     * shipped no matter what else it carries.
     */
    private List<FulfillmentGroup> fulfillmentGroups(CheckoutPreview preview) {
        List<Long> physical = new ArrayList<>();
        List<Long> aiCredit = new ArrayList<>();
        List<Long> subscription = new ArrayList<>();
        for (PreviewLine line : preview.lines()) {
            switch (line.entitlementKind()) {
                case SUBSCRIPTION -> subscription.add(line.lineId());
                case CREDIT -> aiCredit.add(line.lineId());
                default -> physical.add(line.lineId());
            }
        }
        // Ids come from the sequence, not from the checkout: the group table is
        // shared by every checkout, and a derived id would collide.
        List<FulfillmentGroup> groups = new ArrayList<>();
        if (!physical.isEmpty()) {
            groups.add(new FulfillmentGroup(checkouts.nextId(), "PHYSICAL", physical));
        }
        if (!aiCredit.isEmpty()) {
            groups.add(new FulfillmentGroup(checkouts.nextId(), "AI_CREDIT", aiCredit));
        }
        if (!subscription.isEmpty()) {
            groups.add(new FulfillmentGroup(checkouts.nextId(), "SUBSCRIPTION", subscription));
        }
        return groups;
    }

    /**
     * The tenant an entitlement line is granted to.
     *
     * <p>The request may select one of the buyer's workspaces; otherwise the
     * buyer's default mapping chooses it. Either way Billing confirms the
     * verified subject is an active OWNER of that workspace before the preview
     * or confirm proceeds. An unauthorized id or a removed member is refused
     * here, before any stock is reserved or order written.
     */
    private long requireWorkspace(String subjectId, Long selectedWorkspaceId) {
        long workspaceId;
        if (selectedWorkspaceId != null) {
            workspaceId = selectedWorkspaceId;
        } else {
            workspaceId = workspaces.workspaceFor(subjectId).orElseThrow(() -> new ForbiddenException(
                    "buyer " + subjectId + " has no AI workspace to grant an entitlement to"));
        }
        if (!workspaces.canReceivePurchase(subjectId, workspaceId)) {
            throw new ForbiddenException("buyer " + subjectId
                    + " is not an active owner of workspace " + workspaceId);
        }
        return workspaceId;
    }

    private static String hash(List<PreviewLine> lines, ShippingSelection shipping,
            List<Long> couponIds, long discountCents) {
        StringBuilder canonical = new StringBuilder();
        for (PreviewLine line : lines) {
            canonical.append(line.skuId()).append(':').append(line.quantity()).append(':')
                    .append(line.unitPriceCents()).append(':').append(line.shopId()).append(':')
                    .append(line.beneficiaryWorkspaceId()).append(';');
        }
        canonical.append(shipping.method()).append(':').append(shipping.feeCents());
        // The coupons and the discount they produced are part of what the buyer
        // agreed to. Leaving them out would let a coupon appear or vanish
        // between preview and confirm without the hash noticing.
        canonical.append('|').append(couponIds).append(':').append(discountCents);
        try {
            byte[] digest = MessageDigest.getInstance("SHA-256")
                    .digest(canonical.toString().getBytes(StandardCharsets.UTF_8));
            StringBuilder hex = new StringBuilder();
            for (byte b : digest) {
                hex.append(String.format("%02x", b));
            }
            return hex.toString();
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException("SHA-256 is required by the JDK", e);
        }
    }
}
