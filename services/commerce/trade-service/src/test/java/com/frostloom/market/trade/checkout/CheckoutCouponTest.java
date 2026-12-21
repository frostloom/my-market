package com.frostloom.market.trade.checkout;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.trade.order.Checkout;
import com.frostloom.market.trade.order.OrderLine;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.OptionalLong;
import java.util.Set;
import org.junit.jupiter.api.Test;

/**
 * Coupons applied to a checkout.
 *
 * <p>The coupon ledger is Commerce Core's authority, and Trade does not hold a
 * write grant on it. So checkout asks the authority to lock the coupons and
 * receives a discount back; it never computes a discount from a coupon id it
 * was handed. A discount that Trade invented would take money off the total
 * with nothing on the other side, and the order would be cheaper than the
 * coupon ever allowed.
 *
 * <p>The lock is what stops one coupon paying for two checkouts. It happens
 * inside confirm, against the buyer's confirm command, so a retried confirm
 * locks once and a failed confirm gives the coupon back.
 *
 * <p>Each test names the production change that would make it fail.
 */
class CheckoutCouponTest {

    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-12-07T10:00:00Z"), ZoneOffset.UTC);
    private static final long SHOP_A = 7L;
    private static final long SHOP_B = 9L;
    private static final ShippingSelection SHIPPING = new ShippingSelection("flat", 800L);

    private final InMemoryCarts carts = new InMemoryCarts();
    private final InMemoryOffers offers = new InMemoryOffers();
    private final InMemoryCheckouts checkouts = new InMemoryCheckouts();
    private final RecordingInventory inventory = new RecordingInventory();
    private final RecordingOutbox outbox = new RecordingOutbox();
    private final FakeCoupons coupons = new FakeCoupons();
    private final CheckoutService service = new CheckoutService(
            carts, offers, checkouts, inventory, outbox, CLOCK,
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

    /**
     * Fails if the preview ignores the coupons it was given. The buyer must see
     * the amount the coupon takes off before confirming; a preview that showed
     * the full price would be a different purchase from the one confirmed.
     */
    @Test
    void aCouponPreviewShowsTheDiscountAndTheReducedTotal() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 5000L, null);
        coupons.offer("subject-1", 55L, 1000L);

        CheckoutPreview preview = service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                List.of(55L), SHIPPING, "preview-1");

        assertEquals(4800L, preview.payableCents(), "5000 goods + 800 shipping - 1000 coupon");
        assertEquals(1000L, preview.discountCents(), "the preview reports the discount it applied");
        assertEquals(List.of(55L), preview.couponIds(), "and the coupons it applied");
    }

    /**
     * Fails if the discount is subtracted from the total but not from the lines.
     * Every line's allocation must still sum to the payable amount, or a refund
     * computed from the line's allocation returns more than the buyer paid.
     */
    @Test
    void theDiscountIsAllocatedAcrossLinesSoTheyStillSumToPayable() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        carts.seed("subject-1", SHOP_B, 201L, 3L, 1L, "c2");
        offers.offer(101L, 1L, 1990L, null);
        offers.offer(201L, 3L, 333L, null);
        coupons.offer("subject-1", 55L, 1000L);

        CheckoutPreview preview = service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                List.of(55L), SHIPPING, "preview-1");

        long lineTotal = preview.lines().stream().mapToLong(PreviewLine::allocatedCents).sum();
        assertEquals(preview.payableCents(), lineTotal,
                "the lines must sum to the payable amount after the discount");
        long merchantTotal = preview.merchantOrders().stream()
                .mapToLong(PreviewMerchantOrder::payableCents).sum();
        assertEquals(preview.payableCents(), merchantTotal,
                "and so must the merchant orders");
    }

    /**
     * Fails if the coupon is not locked when the order is written. A coupon that
     * is only read at confirm can be spent by a second checkout before the first
     * one pays, and both buyers get the discount from one coupon.
     */
    @Test
    void confirmLocksTheCouponsUnderTheBuyersCommand() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 5000L, null);
        coupons.offer("subject-1", 55L, 1000L);
        CheckoutPreview preview = service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                List.of(55L), SHIPPING, "preview-1");

        Checkout checkout = service.confirm("subject-1", preview.previewId(), preview.hash(), "confirm-1");

        assertEquals(4800L, checkout.payableCents());
        assertEquals(1, coupons.locks.size(), "the coupon is locked exactly once");
        CouponPort.Lock lock = coupons.locks.get(0);
        assertEquals("subject-1", lock.subjectId(), "the lock names the buyer, not a client field");
        assertEquals(checkout.checkoutId(), lock.checkoutId(),
                "the lock is keyed by the order it pays for");
        assertEquals("confirm-1", lock.operationId(),
                "and by the buyer's confirm command, so a retry locks once");
        assertEquals(55L, lock.couponId());
    }

    /**
     * Fails if a failed confirm leaves the coupons locked. The order was never
     * written, so the buyer's coupon must be available again; a lock that
     * outlives its checkout takes the coupon out of circulation for good.
     */
    @Test
    void aFailedConfirmReleasesTheCoupons() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 5000L, null);
        coupons.offer("subject-1", 55L, 1000L);
        CheckoutPreview preview = service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                List.of(55L), SHIPPING, "preview-1");
        checkouts.failNextSave = true;

        assertThrows(IllegalStateException.class,
                () -> service.confirm("subject-1", preview.previewId(), preview.hash(), "confirm-1"));

        assertEquals(1, coupons.releases.size(),
                "the lock is given back when the order was not written");
        assertEquals(coupons.locks.get(0).checkoutId(), coupons.releases.get(0).checkoutId(),
                "the release names the same order the lock did");
    }

    /**
     * Fails if a coupon the buyer does not own is accepted. The discount would
     * come out of another buyer's coupon, and the ledger would record a lock
     * that subject never asked for.
     */
    @Test
    void aCouponOfAnotherSubjectIsRefused() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 5000L, null);
        coupons.offer("subject-2", 55L, 1000L);

        assertThrows(CouponRejectedException.class,
                () -> service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                        List.of(55L), SHIPPING, "preview-1"));
        assertEquals(0, checkouts.previewCount(), "a refused preview writes nothing");
    }

    /**
     * Fails if the discount can exceed the goods value. A coupon larger than the
     * basket would make the payable negative, and the buyer would be owed money
     * for shopping.
     */
    @Test
    void aDiscountLargerThanTheGoodsIsCappedAtTheGoods() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 500L, null);
        coupons.offer("subject-1", 55L, 999_999L);

        CheckoutPreview preview = service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                List.of(55L), SHIPPING, "preview-1");

        assertEquals(800L, preview.payableCents(), "only the shipping is left to pay");
        assertEquals(500L, preview.discountCents(), "the discount never exceeds the goods");
    }

    /**
     * Fails if two previews both hand the coupon to the same buyer without
     * locking, or if confirm locks with a fresh key each time. A retried confirm
     * must lock once: the ledger keys the lock on the operation id.
     */
    @Test
    void aReplayedConfirmLocksTheCouponOnce() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 5000L, null);
        coupons.offer("subject-1", 55L, 1000L);
        CheckoutPreview preview = service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                List.of(55L), SHIPPING, "preview-1");

        service.confirm("subject-1", preview.previewId(), preview.hash(), "same-key");
        service.confirm("subject-1", preview.previewId(), preview.hash(), "same-key");

        assertEquals(1, coupons.locks.size(), "one lock, however often the confirm is replayed");
    }

    /**
     * Fails if the discount is not persisted with the order. The payment binds
     * to the checkout's quote, and the quote must be the discounted one: a
     * checkout that charged full price would keep money the coupon promised to
     * return.
     */
    @Test
    void theConfirmedCheckoutCarriesTheDiscountAndItsCoupons() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 5000L, null);
        coupons.offer("subject-1", 55L, 1000L);
        CheckoutPreview preview = service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                List.of(55L), SHIPPING, "preview-1");

        Checkout checkout = service.confirm("subject-1", preview.previewId(), preview.hash(), "confirm-1");

        assertEquals(1000L, checkouts.discountOf(checkout.checkoutId()),
                "the stored checkout records what the coupon took off");
    }

    /**
     * Fails if confirm drops the compensation rule the ledger reports, or does
     * not freeze it on the checkout. A refund later reads the frozen snapshot,
     * not the template's current value.
     */
    @Test
    void confirmFreezesEachCouponsCompensationRule() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 5000L, null);
        coupons.offer("subject-1", 55L, 1000L);
        coupons.offerRule("subject-1", 55L, true);
        CheckoutPreview preview = service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                List.of(55L), SHIPPING, "preview-1");

        Checkout checkout = service.confirm("subject-1", preview.previewId(), preview.hash(),
                "confirm-1");

        assertEquals(Map.of(55L, true),
                checkouts.compensationRulesOf(checkout.checkoutId()),
                "the order carries the ledger's rule frozen at confirm");
    }

    // ---- fakes ----

    /**
     * Fails if duplicate coupon ids are quoted twice. The preview would show a
     * discount twice and the confirm would lock the same coupon twice.
     */
    @Test
    void duplicateCouponIdsAreAppliedOnce() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 5000L, null);
        coupons.offer("subject-1", 55L, 1000L);

        CheckoutPreview preview = service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                List.of(55L, 55L), SHIPPING, "preview-1");

        assertEquals(4800L, preview.payableCents(), "the coupon discounts once");
        assertEquals(List.of(55L), preview.couponIds(), "duplicates collapse to one");
        Checkout checkout = service.confirm("subject-1", preview.previewId(), preview.hash(),
                "confirm-1");
        assertEquals(1, coupons.locks.size(), "one coupon, one lock");
        assertEquals(4800L, checkout.payableCents());
    }

    /** Fails if a null or non-positive coupon id reaches the quote as a 500. */
    @Test
    void invalidCouponIdsAreA400() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 5000L, null);

        assertThrows(IllegalArgumentException.class, () -> service.previewWithCoupons(
                "subject-1", carts.versionFor("subject-1"),
                java.util.Arrays.asList(55L, null), SHIPPING, "preview-1"));
        assertThrows(IllegalArgumentException.class, () -> service.previewWithCoupons(
                "subject-1", carts.versionFor("subject-1"),
                List.of(0L), SHIPPING, "preview-1"));
    }

    static final class FakeCoupons implements CouponPort {
        private final Map<String, Long> bySubjectAndCoupon = new HashMap<>();
        private final Map<String, Boolean> rules = new HashMap<>();
        final List<Lock> locks = new ArrayList<>();
        final List<Lock> releases = new ArrayList<>();

        void offer(String subjectId, long couponId, long discountCents) {
            bySubjectAndCoupon.put(subjectId + "|" + couponId, discountCents);
        }

        void offerRule(String subjectId, long couponId, boolean compensable) {
            rules.put(subjectId + "|" + couponId, compensable);
        }

        @Override
        public List<CompensationRule> compensationRules(String subjectId, List<Long> couponIds) {
            return couponIds.stream().map(id -> new CompensationRule(id,
                    rules.getOrDefault(subjectId + "|" + id, false))).toList();
        }

        @Override
        public long quote(String subjectId, List<Long> couponIds) {
            long total = 0;
            for (long couponId : couponIds) {
                Long discount = bySubjectAndCoupon.get(subjectId + "|" + couponId);
                if (discount == null) {
                    throw new CouponRejectedException("coupon " + couponId + " is not "
                            + subjectId + "'s");
                }
                total += discount;
            }
            return total;
        }

        @Override
        public void reserve(String subjectId, long checkoutId, List<Long> couponIds,
                String operationId) {
            for (long couponId : couponIds) {
                if (!bySubjectAndCoupon.containsKey(subjectId + "|" + couponId)) {
                    throw new CouponRejectedException("coupon " + couponId + " is not "
                            + subjectId + "'s");
                }
                locks.add(new Lock(subjectId, checkoutId, operationId, couponId));
            }
        }

        @Override
        public void commit(long checkoutId, String operationId) {
        }

        @Override
        public void release(long checkoutId, String operationId) {
            for (Lock lock : locks) {
                if (lock.checkoutId() == checkoutId && lock.operationId().equals(operationId)) {
                    releases.add(lock);
                }
            }
        }
    }

    static final class InMemoryCarts implements CartRepository {
        private final Map<String, List<CartLine>> bySubject = new HashMap<>();
        private final Map<String, Long> version = new HashMap<>();

        void seed(String subject, long shopId, long productId, long skuId, long quantity, String key) {
            List<CartLine> lines = bySubject.computeIfAbsent(subject, k -> new ArrayList<>());
            Optional<CartLine> existing = lines.stream().filter(l -> l.skuId() == skuId).findFirst();
            if (existing.isPresent()) {
                int at = lines.indexOf(existing.get());
                lines.set(at, new CartLine(skuId, productId, shopId,
                        existing.get().quantity() + quantity));
            } else {
                lines.add(new CartLine(skuId, productId, shopId, quantity));
            }
            version.merge(subject, 1L, Long::sum);
        }

        @Override
        public List<CartLine> linesFor(String subject) {
            return List.copyOf(bySubject.getOrDefault(subject, List.of()));
        }

        @Override
        public long versionFor(String subject) {
            return version.getOrDefault(subject, 0L);
        }

        @Override
        public void add(String subject, long skuId, long productId, long shopId, int quantity, String key) {
            seed(subject, shopId, productId, skuId, quantity, key);
        }

        @Override
        public void setQuantity(String subject, long skuId, int quantity) {
        }

        @Override
        public void remove(String subject, long skuId) {
        }
    }

    static final class InMemoryOffers implements OfferReader {
        private final Map<Long, SellableOfferSnapshot> bySku = new HashMap<>();

        void offer(long productId, long skuId, long priceCents, String planRef) {
            bySku.put(skuId, new SellableOfferSnapshot(productId, skuId, priceCents, planRef,
                    planRef == null ? EntitlementKind.NONE : EntitlementKind.CREDIT));
        }

        @Override
        public Optional<SellableOfferSnapshot> offerFor(long skuId) {
            return Optional.ofNullable(bySku.get(skuId));
        }
    }

    static final class InMemoryCheckouts implements CheckoutRepository {
        private final Map<Long, Checkout> byId = new HashMap<>();
        private final Map<String, Checkout> byIdem = new HashMap<>();
        private final Map<Long, PreviewSnapshot> previews = new HashMap<>();
        private final Map<Long, Long> discounts = new HashMap<>();
        private final Map<Long, Map<Long, Boolean>> compensationRules = new HashMap<>();
        private final java.util.Set<Long> consumedPreviews = new java.util.HashSet<>();
        private long nextId = 1;
        boolean failNextSave;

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

        int previewCount() {
            return previews.size();
        }

        long discountOf(long checkoutId) {
            return discounts.getOrDefault(checkoutId, 0L);
        }

        Map<Long, Boolean> compensationRulesOf(long checkoutId) {
            return compensationRules.getOrDefault(checkoutId, Map.of());
        }

        @Override
        public Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
                ShippingSelection shipping) {
            return save(checkout, subjectId, idemKey, quoteVersion, shipping, Map.of(), 0L, List.of());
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
            return save(checkout, subjectId, idemKey, quoteVersion, shipping, reservationByLine,
                    discountCents, couponIds, null, Map.of());
        }

        @Override
        public Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
                ShippingSelection shipping, Map<Long, Long> reservationByLine, long discountCents,
                List<Long> couponIds,
                com.frostloom.market.trade.order.ShippingAddress shippingAddress,
                Map<Long, Boolean> couponCompensationRules) {
            if (failNextSave) {
                failNextSave = false;
                throw new IllegalStateException("the order could not be written");
            }
            byId.put(checkout.checkoutId(), checkout);
            byIdem.put(subjectId + "|" + idemKey, checkout);
            discounts.put(checkout.checkoutId(), discountCents);
            compensationRules.put(checkout.checkoutId(), Map.copyOf(couponCompensationRules));
            return checkout;
        }
    }

    static final class RecordingInventory implements InventoryPort {
        final List<Long> reservations = new ArrayList<>();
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
        }
    }

    static final class RecordingOutbox implements OutboxPort {
        final List<String> events = new ArrayList<>();

        @Override
        public void enqueue(String eventType, long aggregateId, String aggregateRef) {
            events.add(eventType + ":" + aggregateRef);
        }
    }
}
