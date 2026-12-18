package com.frostloom.market.trade.checkout;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotEquals;
import static org.junit.jupiter.api.Assertions.assertSame;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.trade.inventory.InsufficientStockException;
import com.frostloom.market.trade.order.Checkout;
import com.frostloom.market.trade.order.OrderLine;
import com.frostloom.market.trade.order.ShippingAddress;
import com.frostloom.market.trade.analytics.TradeFactRecorder;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Optional;
import java.util.Set;
import org.junit.jupiter.api.Test;

/**
 * Cross-merchant checkout and the deterministic allocation of the payable total.
 *
 * <p>The central rule is arithmetic: every merchant order's payable sums to the
 * checkout's payable, and every line's allocation sums to the same number. A
 * cent that goes missing in the tail is a cent the buyer paid and nobody
 * recorded, or a cent a refund can never return.
 *
 * <p>Each test names the production change that would make it fail.
 */
class CheckoutAllocationTest {

    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-12-06T10:00:00Z"), ZoneOffset.UTC);
    private static final long SHOP_A = 7L;
    private static final long SHOP_B = 9L;

    private final InMemoryCarts carts = new InMemoryCarts();
    private final InMemoryOffers offers = new InMemoryOffers();
    private final InMemoryCheckouts checkouts = new InMemoryCheckouts();
    private final RecordingInventory inventory = new RecordingInventory();
    private final RecordingOutbox outbox = new RecordingOutbox();
    private final InMemoryWorkspaces workspaces = new InMemoryWorkspaces();
    private final CheckoutService service = new CheckoutService(
            carts, offers, checkouts, inventory, outbox, CLOCK, workspaces);

    private static final ShippingSelection SHIPPING = new ShippingSelection("flat", 800L);


    /**
     * Fails if a chosen address is not validated against the buyer, frozen in
     * the preview, and copied into the confirmed order. Preview and confirm
     * must carry the same snapshot even if the address book changes later.
     */
    @Test
    void previewAndConfirmFreezeTheBuyersShippingAddress() {
        String subject = "address-buyer-1";
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);
        ShippingAddress address = new ShippingAddress(5L, "张三", "13800000000",
                "浙江省", "杭州市", "西湖区", "文三路 1 号", "家");
        ShippingAddressReader reader = (subjectId, addressId) ->
                subject.equals(subjectId) && addressId == 5L ? Optional.of(address) : Optional.empty();
        CheckoutService withAddress = new CheckoutService(carts, offers, checkouts, inventory,
                outbox, CLOCK, workspaces, CouponPort.none(), TradeFactRecorder.none(),
                CheckoutService.CheckoutTransactions.direct(), reader);

        CheckoutPreview preview = withAddress.preview(subject, carts.versionFor(subject), SHIPPING,
                null, 5L);
        assertEquals(address, preview.shippingAddress());
        Checkout checkout = withAddress.confirm(subject, preview.previewId(), preview.hash(),
                "confirm-address-1");
        assertEquals(address, checkout.shippingAddress());
        assertThrows(NoSuchElementException.class, () -> withAddress.preview(subject,
                carts.versionFor(subject), SHIPPING, null, 99L));
    }

    @Test
    void previewPayloadRoundTripsShippingAddress() {
        ShippingAddress address = new ShippingAddress(8L, "李四", "13900000000", "上海市",
                "上海市", "浦东新区", "世纪大道 2 号", "公司");
        PreviewSnapshot snapshot = new PreviewSnapshot("subject-a", 1L, "hash", 1L,
                SHIPPING, Instant.parse("2026-12-06T10:15:00Z"), Map.of(), List.of(), List.of(),
                0L, List.of(), address);
        CheckoutPayloadCodec codec = new CheckoutPayloadCodec();
        PreviewSnapshot decoded = codec.decodePreview(codec.encodePreview(snapshot));
        assertEquals(address, decoded.shippingAddress());
    }

    /**
     * Fails if the allocation drops or duplicates a cent across the tail.
     *
     * <p>Two shops, three lines, and a shipping fee that does not divide evenly
     * by weight: the remainder has to go somewhere, and the sum must still be
     * exactly the payable amount.
     */
    @Test
    void crossMerchantSplitSumsExactlyToPayable() {
        String subject = "subject-1";
        carts.seed(subject, SHOP_A, 101L, 1L, 2L, "c1");
        carts.seed(subject, SHOP_A, 102L, 2L, 1L, "c2");
        carts.seed(subject, SHOP_B, 201L, 3L, 3L, "c3");
        offers.offer(101L, 1L, 1990L, null);
        offers.offer(102L, 2L, 500L, null);
        offers.offer(201L, 3L, 333L, null);

        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);
        Checkout checkout = service.confirm(subject, preview.previewId(), preview.hash(), "confirm-1");

        assertEquals(2, checkout.merchantOrders().size(), "one merchant order per shop");
        assertEquals(6279L, checkout.payableCents(), "5479 of goods plus 800 of shipping");

        long merchantTotal = checkout.merchantOrders().stream()
                .mapToLong(o -> o.payableCents()).sum();
        assertEquals(checkout.payableCents(), merchantTotal,
                "merchant orders must sum to the payable amount");

        long lineTotal = checkout.lines().stream().mapToLong(OrderLine::allocatedCents).sum();
        assertEquals(checkout.payableCents(), lineTotal,
                "every line's allocation must sum to the payable amount");
    }

    /**
     * Fails if order-line ids are per-checkout counters. {@code order_line.id}
     * is a primary key in one table shared by every checkout, so two checkouts
     * that both numbered their lines 1..n would collide on the second confirm.
     */
    @Test
    void everyCheckoutNumbersItsLinesGlobally() {
        String subject = "subject-1";
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);
        CheckoutPreview first = service.preview(subject, carts.versionFor(subject), SHIPPING);
        CheckoutPreview second = service.preview(subject, carts.versionFor(subject), SHIPPING);

        assertNotEquals(first.lines().get(0).lineId(), second.lines().get(0).lineId(),
                "two previews must not hand out the same line id");
    }

    /**
     * Fails if merchant-order ids are derived from the shop id. Two shops whose
     * ids differ by a hundred, in adjacent checkouts, would derive one id.
     */
    @Test
    void merchantOrderIdsAreAllocatedNotDerived() {
        String subject = "subject-1";
        carts.seed(subject, 7L, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);
        Checkout first = service.confirm(subject,
                service.preview(subject, carts.versionFor(subject), SHIPPING).previewId(),
                service.preview(subject, carts.versionFor(subject), SHIPPING).hash(), "confirm-1");

        // A second buyer, so the two checkouts do not share a cart.
        String other = "subject-2";
        carts.seed(other, 107L, 201L, 2L, 1L, "c2");
        offers.offer(201L, 2L, 500L, null);
        CheckoutPreview preview = service.preview(other, carts.versionFor(other), SHIPPING);
        Checkout second = service.confirm(other, preview.previewId(), preview.hash(), "confirm-2");

        java.util.Set<Long> ids = new java.util.HashSet<>();
        first.merchantOrders().forEach(o -> ids.add(o.merchantOrderId()));
        second.merchantOrders().forEach(o -> ids.add(o.merchantOrderId()));
        assertEquals(2, ids.size(), "two merchant orders, two ids: " + ids);
    }

    /**
     * Fails if a preview is accepted after the cart changed under it. The buyer
     * agreed to one basket; confirming a different one is not the same purchase.
     */
    @Test
    void confirmRejectsAChangedCart() {
        String subject = "subject-1";
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        carts.seed(subject, SHOP_A, 102L, 2L, 1L, "c2");

        assertThrows(PreviewStaleException.class,
                () -> service.confirm(subject, preview.previewId(), preview.hash(), "confirm-1"));
        assertEquals(0, checkouts.count(), "a refused confirm writes nothing");
    }

    /**
     * Fails if the preview hash does not cover the price. The buyer saw 19.90;
     * if the price moved to 29.90 between preview and confirm, charging the new
     * price silently is the failure this guards.
     */
    @Test
    void confirmRejectsAChangedPrice() {
        String subject = "subject-1";
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        offers.offer(101L, 1L, 2990L, null);

        assertThrows(PreviewStaleException.class,
                () -> service.confirm(subject, preview.previewId(), preview.hash(), "confirm-1"));
        assertEquals(0, inventory.reservations.size(), "a refused confirm reserves no stock");
    }

    /**
     * Fails if stock is not checked before writing the order, or if a partial
     * reservation is left behind when a later line cannot be satisfied.
     */
    @Test
    void insufficientStockReservesNothing() {
        String subject = "subject-1";
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        carts.seed(subject, SHOP_B, 201L, 3L, 1L, "c2");
        offers.offer(101L, 1L, 1990L, null);
        offers.offer(201L, 3L, 333L, null);
        inventory.outOfStock.add(3L);
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        assertThrows(InsufficientStockException.class,
                () -> service.confirm(subject, preview.previewId(), preview.hash(), "confirm-1"));
        assertEquals(0, checkouts.count(), "no checkout is written when stock is short");
        assertEquals(0, inventory.reservations.size(), "the first line's reservation must be rolled back");
    }

    /**
     * Fails if a replayed confirm creates a second checkout. The idempotency key
     * is the buyer's retry; it must return the original order.
     */
    @Test
    void duplicateConfirmReturnsTheOriginalCheckout() {
        String subject = "subject-1";
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        Checkout first = service.confirm(subject, preview.previewId(), preview.hash(), "same-key");
        Checkout second = service.confirm(subject, preview.previewId(), preview.hash(), "same-key");

        assertSame(first, second, "a replayed confirm must return the original checkout");
        assertEquals(1, checkouts.count());
        assertEquals(1, inventory.reservations.size(), "a replay must not reserve stock twice");
    }

    /**
     * Fails if one subject can confirm another's preview. The subject comes from
     * the verified token, and the preview belongs to whoever created it.
     */
    @Test
    void anotherSubjectCannotConfirmThePreview() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);
        CheckoutPreview preview = service.preview("subject-1", carts.versionFor("subject-1"), SHIPPING);

        assertThrows(ForbiddenException.class,
                () -> service.confirm("subject-2", preview.previewId(), preview.hash(), "confirm-1"));
        assertEquals(0, checkouts.count());
    }

    /**
     * Fails if a deployment with no coupon ledger wired quietly accepts a
     * coupon id. The discount would take money off the total with no authority
     * able to release or redeem the coupon, so the order would be cheaper than
     * any coupon allowed and nothing would be holding the coupon.
     */
    @Test
    void couponPreviewIsRefusedWhenNoLedgerIsWired() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);

        CouponRejectedException refusal = assertThrows(CouponRejectedException.class,
                () -> service.previewWithCoupons("subject-1", carts.versionFor("subject-1"),
                        List.of(55L), SHIPPING, "op-1"));

        assertEquals("this deployment accepts no coupons", refusal.getMessage(),
                "the refusal says the deployment has no ledger, not that the coupon is bad");
        assertEquals(0, checkouts.previewCount(), "a refused preview writes nothing");
    }

    /**
     * Fails if AI products are not split into their own fulfilment group. An AI
     * credit is delivered by Billing, not shipped, and mixing it into the
     * physical group would make fulfilment try to post it.
     */
    @Test
    void physicalAndAiLinesLandInSeparateFulfillmentGroups() {
        String subject = "subject-1";
        workspaces.put(subject, "ws-42");
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        carts.seed(subject, SHOP_A, 301L, 4L, 1L, "c2");
        offers.offer(101L, 1L, 1990L, null);
        offers.offer(301L, 4L, 8000L, "plan-standard-monthly");
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        Checkout checkout = service.confirm(subject, preview.previewId(), preview.hash(), "confirm-1");

        long physicalLine = checkout.lines().stream()
                .filter(l -> l.entitlementPlanRef() == null).findFirst().orElseThrow().lineId();
        long aiLine = checkout.lines().stream()
                .filter(l -> "plan-standard-monthly".equals(l.entitlementPlanRef()))
                .findFirst().orElseThrow().lineId();
        assertTrue(checkout.fulfillmentGroups().stream().anyMatch(g -> g.kind().equals("PHYSICAL")
                && g.lineIds().equals(java.util.List.of(physicalLine))),
                "the physical line needs a PHYSICAL group of its own");
        assertTrue(checkout.fulfillmentGroups().stream().anyMatch(g -> g.kind().equals("AI_CREDIT")
                && g.lineIds().equals(java.util.List.of(aiLine))),
                "the AI line needs an AI_CREDIT group of its own");
    }

    /**
     * Fails if a paid AI order cannot be scheduled because nothing wrote the
     * beneficiary. This is the checkout half of the finding: the line the
     * checkout writes must carry the tenant the scheduler needs, or every paid
     * AI order fails after the buyer paid.
     */
    @Test
    void theSchedulerAcceptsEveryLineTheCheckoutWrites() {
        String subject = "subject-1";
        workspaces.put(subject, "ws-42");
        carts.seed(subject, SHOP_A, 301L, 4L, 1L, "c1");
        offers.subscriptionOffer(401L, 5L, 3000L, "7");
        carts.seed(subject, SHOP_A, 401L, 5L, 1L, "c2");
        offers.offer(301L, 4L, 8000L, "plan-standard-monthly");
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        Checkout checkout = service.confirm(subject, preview.previewId(), preview.hash(), "confirm-1");

        for (OrderLine line : checkout.lines()) {
            if ("AI_CREDIT".equals(kindOf(checkout, line)) || "SUBSCRIPTION".equals(kindOf(checkout, line))) {
                assertTrue(line.beneficiaryWorkspaceId() > 0,
                        "line " + line.lineId() + " is an entitlement and needs a tenant");
            }
        }
    }

    private static String kindOf(Checkout checkout, OrderLine line) {
        return checkout.fulfillmentGroups().stream()
                .filter(g -> g.lineIds().contains(line.lineId()))
                .map(g -> g.kind()).findFirst().orElse(null);
    }

    /**
     * Fails if an AI line's beneficiary workspace is never recorded. Trade
     * cannot schedule a grant without a target tenant, and nothing else in the
     * tree writes the column, so every paid AI order would fail at
     * fulfilment — after the buyer paid.
     */
    @Test
    void anAiLineCarriesTheBuyersBeneficiaryWorkspace() {
        String subject = "subject-1";
        workspaces.put(subject, "ws-42");
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        carts.seed(subject, SHOP_A, 301L, 4L, 1L, "c2");
        offers.offer(101L, 1L, 1990L, null);
        offers.offer(301L, 4L, 8000L, "plan-standard-monthly");
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        Checkout checkout = service.confirm(subject, preview.previewId(), preview.hash(), "confirm-1");

        OrderLine aiLine = checkout.lines().stream()
                .filter(l -> "plan-standard-monthly".equals(l.entitlementPlanRef()))
                .findFirst().orElseThrow();
        OrderLine physicalLine = checkout.lines().stream()
                .filter(l -> l.entitlementPlanRef() == null).findFirst().orElseThrow();
        assertEquals(42L, aiLine.beneficiaryWorkspaceId(),
                "the AI line is granted to the buyer's workspace");
        assertEquals(0L, physicalLine.beneficiaryWorkspaceId(),
                "a physical line has no tenant");
    }

    /**
     * Fails if a digital-only order pays a shipping fee or records a physical
     * shipping method. There is nothing to ship, so the buyer pays goods only
     * and the frozen snapshot carries the digital method.
     */
    @Test
    void aDigitalOnlyCheckoutCarriesNoShippingFee() {
        String subject = "subject-1";
        workspaces.put(subject, "ws-42");
        carts.seed(subject, SHOP_A, 301L, 4L, 2L, "c1");
        offers.offer(301L, 4L, 4000L, "plan-credit-1000");

        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        assertEquals(8000L, preview.payableCents(), "2 x 4000 goods, no shipping");
        assertEquals(8000L, preview.lines().get(0).allocatedCents());
        PreviewSnapshot snapshot = checkouts.findPreview(preview.previewId()).orElseThrow();
        assertEquals(ShippingRate.DIGITAL_METHOD, snapshot.shipping().method());
        assertEquals(0L, snapshot.shipping().feeCents());
        Checkout checkout = service.confirm(subject, preview.previewId(), preview.hash(),
                "confirm-digital");
        assertEquals(8000L, checkout.payableCents());
    }

    /** A mixed cart still carries one flat shipping fee for the physical delivery. */
    @Test
    void aMixedCartStillCarriesTheFlatShippingFee() {
        String subject = "subject-1";
        workspaces.put(subject, "ws-42");
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        carts.seed(subject, SHOP_A, 301L, 4L, 1L, "c2");
        offers.offer(101L, 1L, 1990L, null);
        offers.offer(301L, 4L, 8000L, "plan-standard-monthly");

        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        assertEquals(10790L, preview.payableCents(), "1990 + 8000 goods + 800 shipping");
        assertEquals("flat", checkouts.findPreview(preview.previewId()).orElseThrow()
                .shipping().method());
    }

    /**
     * Fails if an AI checkout can be taken with no beneficiary workspace. The
     * grant would have no target, and guessing one credits the wrong tenant.
     * The refusal happens before any stock is reserved or order written.
     */
    @Test
    void anAiCheckoutWithNoWorkspaceIsRefused() {
        String subject = "subject-1";
        carts.seed(subject, SHOP_A, 301L, 4L, 1L, "c1");
        offers.offer(301L, 4L, 8000L, "plan-standard-monthly");

        assertThrows(ForbiddenException.class,
                () -> service.preview(subject, carts.versionFor(subject), SHIPPING));
        assertEquals(0, checkouts.count(), "a refused preview writes no checkout");
        assertEquals(0, inventory.reservations.size(), "and reserves no stock");
    }

    /**
     * Fails if a subscription product is grouped as an AI credit. A monthly
     * card is activated against its plan, not credited as a one-off balance;
     * grouping it with credits makes fulfilment hand the buyer one grant
     * instead of a subscription.
     */
    @Test
    void aSubscriptionLineLandsInItsOwnFulfillmentGroup() {
        String subject = "subject-1";
        workspaces.put(subject, "ws-42");
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        carts.seed(subject, SHOP_A, 401L, 5L, 1L, "c2");
        offers.offer(101L, 1L, 1990L, null);
        offers.subscriptionOffer(401L, 5L, 3000L, "7");
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        Checkout checkout = service.confirm(subject, preview.previewId(), preview.hash(), "confirm-1");

        long subscriptionLine = checkout.lines().stream()
                .filter(l -> "7".equals(l.entitlementPlanRef()))
                .findFirst().orElseThrow().lineId();
        assertTrue(checkout.fulfillmentGroups().stream().anyMatch(g -> g.kind().equals("SUBSCRIPTION")
                        && g.lineIds().equals(java.util.List.of(subscriptionLine))),
                "the subscription line needs a SUBSCRIPTION group: "
                        + checkout.fulfillmentGroups());
        assertTrue(checkout.fulfillmentGroups().stream()
                        .filter(g -> g.kind().equals("AI_CREDIT"))
                        .flatMap(g -> g.lineIds().stream())
                        .noneMatch(id -> id == subscriptionLine),
                "a subscription must not be fulfilled as a credit");
    }

    /**
     * Fails if a preview never expires. A preview is a price the buyer saw; an
     * hour later the shop may have changed it, so confirm must re-check.
     */
    @Test
    void anExpiredPreviewIsRefused() {
        String subject = "subject-1";
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        CheckoutService later = new CheckoutService(carts, offers, checkouts, inventory, outbox,
                Clock.fixed(CLOCK.instant().plusSeconds(3600), ZoneOffset.UTC), workspaces);

        assertThrows(PreviewStaleException.class,
                () -> later.confirm(subject, preview.previewId(), preview.hash(), "confirm-1"));
    }

    /**
     * Fails if two previews of an unchanged cart produce different hashes. The
     * hash must be a function of the offer, not of time or a random id.
     */
    @Test
    void previewHashIsDeterministicForTheSameOffer() {
        carts.seed("subject-1", SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);

        CheckoutPreview first = service.preview("subject-1", carts.versionFor("subject-1"), SHIPPING);
        CheckoutPreview second = service.preview("subject-1", carts.versionFor("subject-1"), SHIPPING);

        assertEquals(first.hash(), second.hash(), "the same offer must hash the same");
        assertNotEquals(first.previewId(), second.previewId(), "each preview is its own record");
    }

    /**
     * Fails if a request can direct an AI purchase to a workspace the buyer
     * does not own. The authority's refusal happens before a preview is stored.
     */
    @Test
    void anExplicitWorkspaceMustBeAuthorized() {
        String subject = "subject-1";
        workspaces.put(subject, "ws-42");
        carts.seed(subject, SHOP_A, 301L, 4L, 1L, "c1");
        offers.offer(301L, 4L, 8000L, "plan-standard-monthly");

        assertThrows(ForbiddenException.class, () -> service.preview(subject,
                carts.versionFor(subject), SHIPPING, 99L));
        assertEquals(0, checkouts.previewCount(), "a refused preview writes nothing");
        assertEquals(0, inventory.reservations.size(), "and reserves no stock");
    }

    /**
     * Fails if a buyer who owns several workspaces can only use the default,
     * or if the preview/order does not carry the workspace they selected.
     */
    @Test
    void aBuyerCanSelectAmongAuthorizedWorkspacesAndTheChoiceIsFrozen() {
        String subject = "subject-1";
        workspaces.put(subject, "ws-42");
        workspaces.allow(subject, 43L);
        carts.seed(subject, SHOP_A, 301L, 4L, 1L, "c1");
        offers.offer(301L, 4L, 8000L, "plan-standard-monthly");

        CheckoutPreview defaultPreview = service.preview(subject, carts.versionFor(subject),
                SHIPPING);
        CheckoutPreview orgPreview = service.preview(subject, carts.versionFor(subject), SHIPPING,
                43L);

        assertEquals(42L, defaultPreview.lines().get(0).beneficiaryWorkspaceId());
        assertEquals(43L, orgPreview.lines().get(0).beneficiaryWorkspaceId());
        assertNotEquals(defaultPreview.hash(), orgPreview.hash(),
                "the selected beneficiary workspace is part of what the buyer previewed");
        Checkout checkout = service.confirm(subject, orgPreview.previewId(), orgPreview.hash(),
                "confirm-org");
        assertEquals(43L, checkout.lines().get(0).beneficiaryWorkspaceId());
    }

    /**
     * Fails if a buyer can submit another buyer's workspace id. Ownership is
     * checked per verified subject, not merely "workspace exists".
     */
    @Test
    void anotherBuyersWorkspaceCannotBeSubmitted() {
        String buyer = "subject-1";
        String other = "subject-2";
        workspaces.put(buyer, "ws-42");
        workspaces.put(other, "ws-43");
        carts.seed(buyer, SHOP_A, 301L, 4L, 1L, "c1");
        offers.offer(301L, 4L, 8000L, "plan-standard-monthly");

        assertThrows(ForbiddenException.class, () -> service.preview(buyer,
                carts.versionFor(buyer), SHIPPING, 43L));
        assertEquals(0, checkouts.previewCount());
    }

    /**
     * Fails if Billing membership is checked only at preview. A member removed
     * between preview and confirm must not still receive the entitlement.
     */
    @Test
    void aRemovedMemberIsRefusedAtConfirm() {
        String subject = "subject-1";
        workspaces.put(subject, "ws-42");
        carts.seed(subject, SHOP_A, 301L, 4L, 1L, "c1");
        offers.offer(301L, 4L, 8000L, "plan-standard-monthly");
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        workspaces.revoke(subject, 42L);

        assertThrows(ForbiddenException.class,
                () -> service.confirm(subject, preview.previewId(), preview.hash(),
                        "confirm-removed"));
        assertEquals(0, checkouts.count(), "a refused confirm writes no checkout");
        assertEquals(0, inventory.reservations.size(), "and reserves no stock");
    }

    // ---- fakes: real behaviour, no mocking framework ----

    static final class InMemoryCarts implements CartRepository {
        private final Map<String, List<CartLine>> bySubject = new HashMap<>();
        private final Map<String, Long> version = new HashMap<>();
        private final Set<String> commands = new HashSet<>();
        private long nextCartId = 1;

        /** Seeds a line directly, bypassing the command key; the port's add is below. */
        long seed(String subject, long shopId, long productId, long skuId, long quantity,
                String idemKey) {
            List<CartLine> lines = bySubject.computeIfAbsent(subject, k -> new ArrayList<>());
            Optional<CartLine> existing = lines.stream().filter(l -> l.skuId() == skuId).findFirst();
            if (existing.isPresent()) {
                int at = lines.indexOf(existing.get());
                lines.set(at, new CartLine(existing.get().skuId(), existing.get().productId(),
                        existing.get().shopId(), existing.get().quantity() + quantity));
            } else {
                lines.add(new CartLine(skuId, productId, shopId, quantity));
            }
            version.merge(subject, 1L, Long::sum);
            return nextCartId;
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
        public void add(String subject, long skuId, long productId, long shopId, int quantity,
                String idemKey) {
            if (!commands.add(subject + "/" + idemKey)) {
                return;
            }
            seed(subject, shopId, productId, skuId, quantity, idemKey);
        }

        @Override
        public void setQuantity(String subject, long skuId, int quantity) {
            List<CartLine> lines = bySubject.computeIfAbsent(subject, k -> new ArrayList<>());
            Optional<CartLine> existing = lines.stream().filter(l -> l.skuId() == skuId).findFirst();
            if (existing.isEmpty()) {
                return;
            }
            if (quantity == 0) {
                lines.remove(existing.get());
            } else {
                int at = lines.indexOf(existing.get());
                lines.set(at, new CartLine(skuId, existing.get().productId(),
                        existing.get().shopId(), quantity));
            }
            version.merge(subject, 1L, Long::sum);
        }

        @Override
        public void remove(String subject, long skuId) {
            setQuantity(subject, skuId, 0);
        }
    }

    /** Fails if confirm reaches the store with a null/blank command key or hash. */
    @Test
    void confirmRequiresACommandKeyAndPreviewHash() {
        String subject = "subject-1";
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);
        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);

        assertThrows(IllegalArgumentException.class,
                () -> service.confirm(subject, preview.previewId(), preview.hash(), " "));
        assertThrows(IllegalArgumentException.class,
                () -> service.confirm(subject, preview.previewId(), null, "confirm-1"));
        assertEquals(0, checkouts.count(), "no checkout is written");
    }

    /**
     * Fails if the preview and merchant order trust the cart line's stored
     * shopId instead of the catalog's current offer. A forged cart row must not
     * attribute the sale to another shop.
     */
    @Test
    void previewUsesTheCatalogShopNotTheStoredCartShop() {
        String subject = "subject-1";
        carts.seed(subject, SHOP_A, 101L, 1L, 1L, "c1");
        offers.offer(101L, 1L, 1990L, null);
        offers.catalogShop(101L, SHOP_B);

        CheckoutPreview preview = service.preview(subject, carts.versionFor(subject), SHIPPING);
        assertEquals(SHOP_B, preview.lines().get(0).shopId());
        Checkout checkout = service.confirm(subject, preview.previewId(), preview.hash(), "confirm-1");
        assertEquals(SHOP_B, checkout.merchantOrders().get(0).shopId());
    }

    static final class InMemoryOffers implements OfferReader {
        private final Map<Long, SellableOfferSnapshot> bySku = new HashMap<>();
        private final Map<Long, Long> catalogShops = new HashMap<>();

        void catalogShop(long productId, long shopId) {
            catalogShops.put(productId, shopId);
        }

        @Override
        public java.util.Optional<CatalogueEntry> sellable(long productId) {
            Long shopId = catalogShops.get(productId);
            if (shopId == null) {
                return java.util.Optional.empty();
            }
            SellableOfferSnapshot offer = bySku.values().stream()
                    .filter(o -> o.productId() == productId).findFirst().orElse(null);
            long skuId = offer == null ? productId : offer.skuId();
            return java.util.Optional.of(new CatalogueEntry(productId, skuId, shopId, 1L, "shop", "p",
                    "", false, EntitlementKind.NONE, "", offer == null ? 0 : offer.priceCents(),
                    1, 10, 1));
        }

        void offer(long productId, long skuId, long priceCents, String entitlementPlanRef) {
            bySku.put(skuId, new SellableOfferSnapshot(productId, skuId, priceCents, entitlementPlanRef,
                    entitlementPlanRef == null ? EntitlementKind.NONE : EntitlementKind.CREDIT));
        }

        void subscriptionOffer(long productId, long skuId, long priceCents, String planRef) {
            bySku.put(skuId, new SellableOfferSnapshot(productId, skuId, priceCents, planRef,
                    EntitlementKind.SUBSCRIPTION));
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
        public java.util.Optional<PreviewSnapshot> findPreview(long previewId) {
            return java.util.Optional.ofNullable(previews.get(previewId));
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

        int count() {
            return byId.size();
        }

        int previewCount() {
            return previews.size();
        }
    }

    static final class RecordingInventory implements InventoryPort {
        final List<Long> reservations = new ArrayList<>();
        final List<Long> committed = new ArrayList<>();
        final java.util.Set<Long> outOfStock = new java.util.HashSet<>();
        private long nextId = 1;

        @Override
        public long reserve(String buyerSubjectId, long skuId, long quantity, String idemKey) {
            if (outOfStock.contains(skuId)) {
                throw new com.frostloom.market.trade.inventory.InsufficientStockException(
                        "sku " + skuId + " is out of stock");
            }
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

    /** The buyer's personal workspace, as the AI tenant a grant targets. */
    static final class InMemoryWorkspaces implements BeneficiaryWorkspacePort {
        private final Map<String, String> bySubject = new HashMap<>();
        private final Map<String, Set<Long>> authorized = new HashMap<>();

        void put(String subjectId, String workspaceId) {
            bySubject.put(subjectId, workspaceId);
            try {
                allow(subjectId, Long.parseLong(workspaceId.substring(3)));
            } catch (RuntimeException ignored) {
                // Non-numeric ids are already unresolved defaults.
            }
        }

        void allow(String subjectId, long workspaceId) {
            authorized.computeIfAbsent(subjectId, k -> new HashSet<>()).add(workspaceId);
        }

        void revoke(String subjectId, long workspaceId) {
            Set<Long> allowed = authorized.get(subjectId);
            if (allowed != null) {
                allowed.remove(workspaceId);
            }
        }

        @Override
        public boolean canReceivePurchase(String subjectId, long workspaceId) {
            return authorized.getOrDefault(subjectId, Set.of()).contains(workspaceId);
        }

        @Override
        public java.util.OptionalLong workspaceFor(String subjectId) {
            String workspace = bySubject.get(subjectId);
            if (workspace == null || !workspace.startsWith("ws-")) {
                return java.util.OptionalLong.empty();
            }
            try {
                return java.util.OptionalLong.of(Long.parseLong(workspace.substring(3)));
            } catch (NumberFormatException notNumeric) {
                return java.util.OptionalLong.empty();
            }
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
