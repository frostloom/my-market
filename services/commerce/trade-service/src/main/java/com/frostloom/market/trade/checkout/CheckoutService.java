package com.frostloom.market.trade.checkout;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.trade.inventory.InsufficientStockException;
import com.frostloom.market.trade.order.Checkout;
import com.frostloom.market.trade.order.FulfillmentGroup;
import com.frostloom.market.trade.order.MerchantOrder;
import com.frostloom.market.trade.order.OrderLine;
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
import java.util.Optional;

/**
 * Cross-merchant checkout.
 *
 * <p>Preview freezes what the buyer saw; confirm re-reads the live offers,
 * refuses if anything moved, and then writes the checkout, its reservations and
 * the payment-due task together.
 *
 * <p>The shipping fee is spread over the lines by goods value, with the integer
 * remainder handed out one fen at a time in line order, so the line allocations
 * always sum to exactly the payable amount (see {@link Allocator}).
 *
 * <p>Coupons are not yet accepted here: {@link #previewWithCoupons} is the seam
 * the coupon ledger will plug into, and it refuses until that integration
 * exists (Task 8's ledger owns the coupon rules; the checkout side is pending).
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

    public CheckoutService(CartRepository carts, OfferReader offers, CheckoutRepository checkouts,
            InventoryPort inventory, OutboxPort outbox, Clock clock,
            BeneficiaryWorkspacePort workspaces) {
        this.carts = carts;
        this.offers = offers;
        this.checkouts = checkouts;
        this.inventory = inventory;
        this.outbox = outbox;
        this.clock = clock;
        this.workspaces = workspaces;
    }

    public CheckoutPreview preview(String subjectId, long cartId, long cartVersion,
            ShippingSelection shipping) {
        if (carts.versionFor(subjectId) != cartVersion) {
            throw new PreviewStaleException("the cart changed");
        }
        return buildPreview(subjectId, cartVersion, shipping);
    }

    public CheckoutPreview previewWithCoupons(String subjectId, long cartId, long cartVersion,
            List<Long> couponIds, ShippingSelection shipping, String couponOperationId) {
        throw new UnsupportedOperationException(
                "coupons are not accepted until the coupon ledger exists (Task 8)");
    }

    public Checkout confirm(String subjectId, long previewId, String previewHash, String idemKey) {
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
        CheckoutPreview live = buildPreview(subjectId, snapshot.cartVersion(), snapshot.shipping());
        if (!live.hash().equals(previewHash)) {
            throw new PreviewStaleException("the offer changed since the preview was taken");
        }

        List<Long> reserved = new ArrayList<>();
        try {
            List<OrderLine> lines = new ArrayList<>();
            for (PreviewLine line : live.lines()) {
                long reservation = inventory.reserve(line.skuId(), line.quantity(), idemKey + ":" + line.lineId());
                reserved.add(reservation);
                lines.add(new OrderLine(line.lineId(), line.skuId(), line.productId(), line.shopId(),
                        line.quantity(), line.unitPriceCents(), line.allocatedCents(),
                        snapshot.planRefs().get(line.skuId()), line.beneficiaryWorkspaceId()));
            }
            long checkoutId = checkouts.nextId();
            Checkout checkout = new Checkout(checkoutId, live.payableCents(), lines,
                    merchantOrders(live, checkoutId), fulfillmentGroups(live, checkoutId));
            outbox.enqueue("PAYMENT_DUE", "checkout:" + checkoutId);
            return checkouts.save(checkout, subjectId, idemKey);
        } catch (RuntimeException failure) {
            for (long reservation : reserved) {
                inventory.release(reservation);
            }
            throw failure;
        }
    }

    private CheckoutPreview buildPreview(String subjectId, long cartVersion, ShippingSelection shipping) {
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
        long[] allocated = Allocator.allocate(goodsPerLine, shipping.feeCents());
        List<PreviewLine> lines = new ArrayList<>();
        Map<Long, String> planRefs = new LinkedHashMap<>();
        for (int i = 0; i < cartLines.size(); i++) {
            CartLine cartLine = cartLines.get(i);
            SellableOfferSnapshot offer = resolved.get(i);
            lines.add(new PreviewLine(i + 1L, cartLine.skuId(), cartLine.productId(), cartLine.shopId(),
                    cartLine.quantity(), offer.priceCents(), allocated[i], offer.entitlementPlanRef(),
                    offer.entitlementKind(),
                    offer.entitlementKind() == EntitlementKind.NONE
                            ? 0L : requireWorkspace(subjectId)));
            planRefs.put(cartLine.skuId(), offer.entitlementPlanRef());
        }
        long payable = goods + shipping.feeCents();
        long previewId = checkouts.nextId();
        String hash = hash(lines, shipping);
        Instant expiresAt = clock.instant().plus(PREVIEW_TTL);
        checkouts.savePreview(previewId, new PreviewSnapshot(subjectId, cartVersion, shipping, expiresAt, planRefs));
        return new CheckoutPreview(previewId, hash, payable, lines,
                previewMerchantOrders(lines), expiresAt);
    }

    private static List<PreviewMerchantOrder> previewMerchantOrders(List<PreviewLine> lines) {
        Map<Long, List<PreviewLine>> byShop = new LinkedHashMap<>();
        for (PreviewLine line : lines) {
            byShop.computeIfAbsent(line.shopId(), k -> new ArrayList<>()).add(line);
        }
        List<PreviewMerchantOrder> orders = new ArrayList<>();
        for (Map.Entry<Long, List<PreviewLine>> entry : byShop.entrySet()) {
            long payable = entry.getValue().stream().mapToLong(PreviewLine::allocatedCents).sum();
            orders.add(new PreviewMerchantOrder(entry.getKey(), payable,
                    entry.getValue().stream().map(PreviewLine::lineId).toList()));
        }
        return orders;
    }

    private static List<MerchantOrder> merchantOrders(CheckoutPreview preview, long checkoutId) {
        return merchantOrdersFromLines(preview.lines()).stream()
                .map(o -> new MerchantOrder(checkoutId * 100 + o.shopId(), o.shopId(),
                        o.payableCents(), o.lineIds()))
                .toList();
    }

    private static List<MerchantOrder> merchantOrdersFromLines(List<PreviewLine> lines) {
        Map<Long, List<PreviewLine>> byShop = new LinkedHashMap<>();
        for (PreviewLine line : lines) {
            byShop.computeIfAbsent(line.shopId(), k -> new ArrayList<>()).add(line);
        }
        List<MerchantOrder> orders = new ArrayList<>();
        for (Map.Entry<Long, List<PreviewLine>> entry : byShop.entrySet()) {
            long payable = entry.getValue().stream().mapToLong(PreviewLine::allocatedCents).sum();
            orders.add(new MerchantOrder(entry.getKey(), entry.getKey(), payable,
                    entry.getValue().stream().map(PreviewLine::lineId).toList()));
        }
        return orders;
    }

    /**
     * Splits the checkout by how each line is delivered.
     *
     * <p>The offer's entitlement kind decides, not the presence of a plan
     * reference: a monthly subscription and a one-off top-up both name a plan,
     * but one is activated and the other is credited. A physical line is
     * shipped no matter what else it carries.
     */
    private static List<FulfillmentGroup> fulfillmentGroups(CheckoutPreview preview, long checkoutId) {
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
        List<FulfillmentGroup> groups = new ArrayList<>();
        if (!physical.isEmpty()) {
            groups.add(new FulfillmentGroup(checkoutId * 10 + 1, "PHYSICAL", physical));
        }
        if (!aiCredit.isEmpty()) {
            groups.add(new FulfillmentGroup(checkoutId * 10 + 2, "AI_CREDIT", aiCredit));
        }
        if (!subscription.isEmpty()) {
            groups.add(new FulfillmentGroup(checkoutId * 10 + 3, "SUBSCRIPTION", subscription));
        }
        return groups;
    }

    /**
     * The tenant an entitlement line is granted to.
     *
     * <p>Resolved from the verified buyer, never from the request. An AI line
     * with no workspace is refused here rather than at fulfilment: the grant
     * would have no target, and guessing one credits the wrong tenant after the
     * buyer has paid.
     */
    private long requireWorkspace(String subjectId) {
        return workspaces.workspaceFor(subjectId).orElseThrow(() -> new ForbiddenException(
                "buyer " + subjectId + " has no AI workspace to grant an entitlement to"));
    }

    private static String hash(List<PreviewLine> lines, ShippingSelection shipping) {
        StringBuilder canonical = new StringBuilder();
        for (PreviewLine line : lines) {
            canonical.append(line.skuId()).append(':').append(line.quantity()).append(':')
                    .append(line.unitPriceCents()).append(':').append(line.shopId()).append(';');
        }
        canonical.append(shipping.method()).append(':').append(shipping.feeCents());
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
