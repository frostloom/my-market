package com.frostloom.market.trade.web;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.BeneficiaryWorkspacePort;
import com.frostloom.market.trade.checkout.CartLine;
import com.frostloom.market.trade.checkout.CartRepository;
import com.frostloom.market.trade.checkout.CartService;
import com.frostloom.market.trade.checkout.CheckoutPreview;
import com.frostloom.market.trade.checkout.CheckoutRepository;
import com.frostloom.market.trade.checkout.CheckoutService;
import com.frostloom.market.trade.checkout.ForbiddenException;
import com.frostloom.market.trade.checkout.PreviewLine;
import com.frostloom.market.trade.checkout.PreviewSnapshot;
import com.frostloom.market.trade.checkout.PreviewStaleException;
import com.frostloom.market.trade.checkout.ShippingSelection;
import com.frostloom.market.trade.order.Checkout;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.OptionalLong;
import org.junit.jupiter.api.Test;

/**
 * The customer-facing controllers.
 *
 * <p>They are exercised directly, not through MockMvc: the security filter chain
 * is a separate concern ({@code TradeSecurityTest}) and the resolver is tested
 * in the starter. What is tested here is each controller's own decision — above
 * all, that the buyer is the verified principal and never a field in the body.
 *
 * <p>Each test names the production change that would make it fail.
 */
class CustomerControllerTest {

    private static final Clock CLOCK =
            Clock.fixed(Instant.parse("2026-12-06T10:00:00Z"), ZoneOffset.UTC);
    private static final ShippingSelection SHIPPING = new ShippingSelection("flat", 800L);

    private final InMemoryCarts carts = new InMemoryCarts();
    private final InMemoryCheckouts checkouts = new InMemoryCheckouts();
    private final InMemoryOffers offers = new InMemoryOffers();
    private final CartService cartService = new CartService(carts);
    private final FakeCoupons coupons = new FakeCoupons();
    private final CheckoutService checkoutService = new CheckoutService(carts, offers, checkouts,
            new RecordingInventory(), (event, aggregateId, ref) -> { }, CLOCK,
            new BeneficiaryWorkspacePort() {
                @Override
                public OptionalLong workspaceFor(String subjectId) {
                    return OptionalLong.empty();
                }

                @Override
                public boolean canReceivePurchase(String subjectId, long workspaceId) {
                    return false;
                }
            }, coupons);

    private final CartController cartController = new CartController(cartService, carts, offers);
    private final CheckoutController checkoutController = new CheckoutController(checkoutService);

    private static PrincipalContext buyer(String subject) {
        return new PrincipalContext(subject, "https://issuer.example/realms/my-market",
                List.of("customer"), Instant.parse("2030-01-01T00:00:00Z"), false);
    }

    /**
     * Fails if an add is applied to the body's subject. The subject comes from
     * the token; a body field would let one account fill another's cart.
     */
    @Test
    void anAddLandsInTheVerifiedBuyersCart() {
        offers.offer(11L, 1990L);
        cartController.add(buyer("subject-1"),
                new CartController.AddLineRequest(11L, 11L, 7L, 2, "op-1", "forged"));

        assertEquals(1, carts.linesFor("subject-1").size());
        assertEquals(0, carts.linesFor("forged").size());
    }

    /**
     * Fails if the cart view does not report its version. The version is what a
     * checkout preview binds to; a client that cannot read it cannot confirm
     * safely.
     */
    @Test
    void theCartViewCarriesTheVersion() {
        offers.offer(11L, 1990L);
        cartController.add(buyer("subject-1"),
                new CartController.AddLineRequest(11L, 11L, 7L, 1, "op-1", null));
        long version = carts.versionFor("subject-1");

        CartController.CartView view = cartController.view(buyer("subject-1")).getBody();

        assertEquals(version, view.cartVersion());
        assertEquals(1, view.lines().size());
    }

    /**
     * Fails if the cart view drops the fields the page renders. The customer app
     * shows a product name, a unit price and a payable total; the cart stores
     * none of them, so the view reads the catalog and the shipping rate.
     */
    @Test
    void theCartViewCarriesTheFieldsThePageRenders() {
        offers.offer(11L, 1990L);
        offers.name(11L, "机械键盘");
        cartController.add(buyer("subject-1"),
                new CartController.AddLineRequest(11L, 11L, 7L, 2, "op-1", null));

        CartController.CartView view = cartController.view(buyer("subject-1")).getBody();

        CartController.LineView line = view.lines().get(0);
        assertEquals("11", line.lineId(), "the page keys its list by the line id");
        assertEquals("subject-1", view.cartId(), "the cart is the buyer's, and its id is the buyer");
        assertEquals("机械键盘", line.productName());
        assertEquals(1990L, line.unitPriceCents());
        assertEquals(2L, line.quantity());
        assertEquals(800L, view.shippingCents(), "the flat rate is the first release's shipping");
        assertEquals(4780L, view.payableCents(), "2 × 1990 plus 800 of shipping");
    }

    /** A cart with only AI lines has nothing to ship and quotes no shipping fee. */
    @Test
    void aDigitalOnlyCartCarriesNoShippingFee() {
        offers.creditOffer(12L, 1990L, "plan-credit-1000");
        cartController.add(buyer("subject-1"),
                new CartController.AddLineRequest(12L, 12L, 7L, 2, "op-1", null));

        CartController.CartView view = cartController.view(buyer("subject-1")).getBody();

        assertEquals(0L, view.shippingCents());
        assertEquals(3980L, view.payableCents(), "2 × 1990 goods only");
    }

    /**
     * Fails if a one-shot checkout does not exist. The customer app posts to
     * {@code /api/checkout} with a cart id and an operation id; the endpoint is
     * a preview and a confirm in one command, and the operation id is what
     * makes a retried click return the same order.
     */
    @Test
    void aOneShotCheckoutPreviewsAndConfirms() {
        carts.add("subject-1", 11L, 11L, 7L, 1, "add-1");
        offers.offer(11L, 1990L);

        CheckoutController.OrderView order = checkoutController.checkout(buyer("subject-1"),
                new CheckoutController.CheckoutRequest("cart-1", "op-1", null)).getBody();

        assertEquals(2790L, order.payableCents());
        assertEquals("PENDING_PAYMENT", order.status());
        assertTrue(!order.merchantOrderIds().isEmpty(), "the order names its merchant orders");
    }

    /**
     * Fails if an add without a client command key is accepted. The key is the
     * idempotency token; without it a retried add doubles the quantity.
     */
    @Test
    void anAddNeedsTheClientsCommandKey() {
        offers.offer(11L, 1990L);
        assertThrows(IllegalArgumentException.class, () -> cartController.add(buyer("subject-1"),
                new CartController.AddLineRequest(11L, 11L, 7L, 1, null, null)));
    }

    /** Fails if an add trusts client ids instead of the sellable catalog offer. */
    @Test
    void anAddMustNameAMatchingSellableProduct() {
        offers.offer(11L, 1990L);

        assertThrows(IllegalArgumentException.class, () -> cartController.add(
                buyer("subject-1"), new CartController.AddLineRequest(null, null, 7L, 1, "op-1", null)));
        assertThrows(IllegalArgumentException.class, () -> cartController.add(
                buyer("subject-1"), new CartController.AddLineRequest(11L, 12L, 7L, 1, "op-1", null)));
        assertThrows(IllegalArgumentException.class, () -> cartController.add(
                buyer("subject-1"), new CartController.AddLineRequest(99L, 99L, 7L, 1, "op-1", null)));
        assertTrue(carts.linesFor("subject-1").isEmpty());
    }

    /** Fails if a cart quantity patch omitting quantity deletes the line. */
    @Test
    void aQuantityPatchNeedsAnExplicitQuantity() {
        offers.offer(11L, 1990L);
        cartController.add(buyer("subject-1"),
                new CartController.AddLineRequest(11L, 11L, 7L, 2, "op-1", null));

        assertThrows(IllegalArgumentException.class, () -> cartController.setQuantity(
                buyer("subject-1"), 11L, new CartController.SetQuantityRequest(null, null)));
        assertEquals(2, carts.linesFor("subject-1").get(0).quantity());
    }

    /**
     * Fails if a coupon the buyer names never reaches the checkout service.
     * The preview is where the buyer sees the discount before confirming; a
     * controller that dropped the ids would show full price and charge full
     * price, and the coupon would never be used.
     */
    @Test
    void aPreviewCarriesTheCouponsTheBuyerNamed() {
        carts.add("subject-1", 11L, 11L, 7L, 1, "op-1");
        offers.offer(11L, 1990L);
        coupons.offer("subject-1", 55L, 500L);

        CheckoutController.PreviewView view = checkoutController.preview(buyer("subject-1"),
                new CheckoutController.PreviewRequest(null, List.of(55L), "flat", 800L, null))
                .getBody();

        assertEquals(2290L, view.payableCents(), "1990 goods + 800 shipping - 500 coupon");
        assertEquals(500L, view.discountCents());
        assertEquals(List.of(55L), view.couponIds());
    }

    /**
     * Fails if the coupon id comes from the body's subject. A coupon id is not
     * an ownership claim; the ledger checks it against the verified buyer, and
     * a body field would let one account spend another's coupon.
     */
    @Test
    void aCouponOfAnotherSubjectIsRefusedAtPreview() {
        carts.add("subject-1", 11L, 11L, 7L, 1, "op-1");
        offers.offer(11L, 1990L);
        coupons.offer("subject-2", 55L, 500L);

        assertThrows(com.frostloom.market.trade.checkout.CouponRejectedException.class,
                () -> checkoutController.preview(buyer("subject-1"),
                        new CheckoutController.PreviewRequest(null, List.of(55L), "flat", 800L,
                                "subject-2")));
    }

    /**
     * Fails if the preview is built for the body's subject. The preview is the
     * buyer's own cart; another subject's cart is a different purchase.
     */
    @Test
    void aPreviewIsBuiltForTheVerifiedBuyer() {
        carts.add("subject-1", 11L, 11L, 7L, 1, "op-1");
        offers.offer(11L, 1990L);

        CheckoutController.PreviewView view = checkoutController.preview(buyer("subject-1"),
                new CheckoutController.PreviewRequest(null, "flat", 800L, null)).getBody();

        assertEquals(2790L, view.payableCents(), "1990 of goods plus 800 of shipping");
        assertEquals(1, view.lines().size());
    }

    /**
     * Fails if the shipping fee comes from the request. The fee is the
     * platform's, not the buyer's: a client that sends a smaller one would be
     * previewing and then confirming a total it chose.
     */
    @Test
    void theShippingFeeIsThePlatformsNotTheRequests() {
        carts.add("subject-1", 11L, 11L, 7L, 1, "op-1");
        offers.offer(11L, 1990L);

        CheckoutController.PreviewView view = checkoutController.preview(buyer("subject-1"),
                new CheckoutController.PreviewRequest(null, "flat", 0L, null)).getBody();

        assertEquals(2790L, view.payableCents(),
                "1990 of goods plus the platform's 800, not the request's 0");
    }

    /**
     * Fails if a preview of another subject's cart is served. The preview id is
     * not a secret; only its owner may build one from it.
     */
    @Test
    void aConfirmOfSomeoneElsesPreviewIsForbidden() {
        carts.add("subject-1", 11L, 11L, 7L, 1, "op-1");
        offers.offer(11L, 1990L);
        CheckoutController.PreviewView preview = checkoutController.preview(buyer("subject-1"),
                new CheckoutController.PreviewRequest(null, "flat", 800L, null)).getBody();

        assertThrows(ForbiddenException.class, () -> checkoutController.confirm(buyer("subject-2"),
                new CheckoutController.ConfirmRequest(preview.previewId(), preview.hash(), "op-1", null)));
    }

    /**
     * Fails if confirm ignores the preview hash. A price that moved between
     * preview and confirm must be a refusal, not a charge at the new price.
     */
    @Test
    void aConfirmWithAStaleHashIsRefused() {
        carts.add("subject-1", 11L, 11L, 7L, 1, "op-1");
        offers.offer(11L, 1990L);
        CheckoutController.PreviewView preview = checkoutController.preview(buyer("subject-1"),
                new CheckoutController.PreviewRequest(null, "flat", 800L, null)).getBody();
        offers.offer(11L, 2990L);

        assertThrows(PreviewStaleException.class, () -> checkoutController.confirm(buyer("subject-1"),
                new CheckoutController.ConfirmRequest(preview.previewId(), preview.hash(), "op-1", null)));
    }

    /** Records the reservations a confirm makes; the release path is not exercised here. */
    static final class RecordingInventory
            implements com.frostloom.market.trade.checkout.InventoryPort {
        final List<Long> reservations = new ArrayList<>();
        final List<Long> committed = new ArrayList<>();
        private long nextId = 1;

        @Override
        public long reserve(String buyerSubjectId, long skuId, long quantity, String idemKey) {
            long id = nextId++;
            reservations.add(id);
            return id;
        }

        @Override
        public void release(long reservationId) {
            reservations.remove(reservationId);
        }

        @Override
        public void commit(long reservationId) {
            reservations.remove(reservationId);
            committed.add(reservationId);
        }

    }

    // ---- fakes ----

    /** A coupon ledger keyed by subject and coupon, as checkout sees it. */
    static final class FakeCoupons implements com.frostloom.market.trade.checkout.CouponPort {
        private final Map<String, Long> bySubjectAndCoupon = new HashMap<>();

        void offer(String subjectId, long couponId, long discountCents) {
            bySubjectAndCoupon.put(subjectId + "|" + couponId, discountCents);
        }

        @Override
        public long quote(String subjectId, List<Long> couponIds) {
            long total = 0;
            for (long couponId : couponIds) {
                Long discount = bySubjectAndCoupon.get(subjectId + "|" + couponId);
                if (discount == null) {
                    throw new com.frostloom.market.trade.checkout.CouponRejectedException(
                            "coupon " + couponId + " is not " + subjectId + "'s");
                }
                total += discount;
            }
            return total;
        }

        @Override
        public void reserve(String subjectId, long checkoutId, List<Long> couponIds,
                String operationId) {
            quote(subjectId, couponIds);
        }

        @Override
        public void commit(long checkoutId, String operationId) {
        }

        @Override
        public void release(long checkoutId, String operationId) {
        }
    }

    static final class InMemoryCarts implements CartRepository {
        private final Map<String, List<CartLine>> bySubject = new HashMap<>();
        private final Map<String, Long> versions = new HashMap<>();

        @Override
        public List<CartLine> linesFor(String subject) {
            return List.copyOf(bySubject.getOrDefault(subject, List.of()));
        }

        @Override
        public long versionFor(String subject) {
            return versions.getOrDefault(subject, 0L);
        }

        @Override
        public void add(String subject, long skuId, long productId, long shopId, int quantity,
                String idemKey) {
            List<CartLine> lines = bySubject.computeIfAbsent(subject, k -> new ArrayList<>());
            Optional<CartLine> existing =
                    lines.stream().filter(line -> line.skuId() == skuId).findFirst();
            if (existing.isPresent()) {
                CartLine line = existing.get();
                lines.set(lines.indexOf(line), new CartLine(skuId, line.productId(), line.shopId(),
                        line.quantity() + quantity));
            } else {
                lines.add(new CartLine(skuId, productId, shopId, quantity));
            }
            versions.merge(subject, 1L, Long::sum);
        }

        @Override
        public void setQuantity(String subject, long skuId, int quantity) {
            List<CartLine> lines = bySubject.getOrDefault(subject, List.of());
            Optional<CartLine> existing =
                    lines.stream().filter(line -> line.skuId() == skuId).findFirst();
            if (existing.isEmpty()) {
                return;
            }
            lines.remove(existing.get());
            if (quantity > 0) {
                lines.add(new CartLine(skuId, existing.get().productId(), existing.get().shopId(),
                        quantity));
            }
            versions.merge(subject, 1L, Long::sum);
        }

        @Override
        public void remove(String subject, long skuId) {
            setQuantity(subject, skuId, 0);
        }
    }

    static final class InMemoryOffers implements com.frostloom.market.trade.checkout.OfferReader {
        private final Map<Long, com.frostloom.market.catalog.SellableOfferSnapshot> bySku =
                new HashMap<>();

        private final Map<Long, String> names = new HashMap<>();

        void name(long skuId, String productName) {
            names.put(skuId, productName);
        }

        void offer(long skuId, long priceCents) {
            bySku.put(skuId, new com.frostloom.market.catalog.SellableOfferSnapshot(skuId, skuId,
                    priceCents, null, com.frostloom.market.catalog.EntitlementKind.NONE));
        }

        void offer(long skuId, long priceCents, String planRef) {
            bySku.put(skuId, new com.frostloom.market.catalog.SellableOfferSnapshot(skuId, skuId,
                    priceCents, planRef, com.frostloom.market.catalog.EntitlementKind.CREDIT));
        }

        void creditOffer(long skuId, long priceCents, String planRef) {
            offer(skuId, priceCents, planRef);
        }

        @Override
        public Optional<com.frostloom.market.catalog.SellableOfferSnapshot> offerFor(long skuId) {
            return Optional.ofNullable(bySku.get(skuId));
        }

        @Override
        public Optional<String> nameFor(long skuId) {
            return Optional.ofNullable(names.get(skuId));
        }
    }

    static final class InMemoryCheckouts implements CheckoutRepository {
        private final Map<Long, Checkout> byId = new HashMap<>();
        private final Map<String, Checkout> byIdem = new HashMap<>();
        private final Map<Long, PreviewSnapshot> previews = new HashMap<>();
        private final java.util.Set<Long> consumedPreviews = new java.util.HashSet<>();
        private long nextId = 1;

        @Override
        public long nextId() {
            return nextId++;
        }

        @Override
        public void savePreview(long previewId, PreviewSnapshot snapshot) {
            previews.put(previewId, snapshot);
        }

        @Override
        public Optional<PreviewSnapshot> findPreview(long previewId) {
            return Optional.ofNullable(previews.get(previewId));
        }

        @Override
        public boolean consumePreview(long previewId, String subjectId) {
            return consumedPreviews.add(previewId);
        }

        @Override
        public Optional<Checkout> findByIdemKey(String subjectId, String idemKey) {
            return Optional.ofNullable(byIdem.get(subjectId + "|" + idemKey));
        }

        @Override
        public Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
                ShippingSelection shipping) {
            return save(checkout, subjectId, idemKey, quoteVersion, shipping, Map.of());
        }

        @Override
        public Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
                ShippingSelection shipping, Map<Long, Long> reservationByLine) {
            return save(checkout, subjectId, idemKey, quoteVersion, shipping, reservationByLine, 0L,
                    List.of());
        }

        @Override
        public Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
                ShippingSelection shipping, Map<Long, Long> reservationByLine, long discountCents,
                List<Long> couponIds) {
            byId.put(checkout.checkoutId(), checkout);
            byIdem.put(subjectId + "|" + idemKey, checkout);
            return checkout;
        }
    }

    /** Only used by the checkout service's preview path in these tests. */
    static List<PreviewLine> linesOf(CheckoutPreview preview) {
        return preview.lines();
    }
}
