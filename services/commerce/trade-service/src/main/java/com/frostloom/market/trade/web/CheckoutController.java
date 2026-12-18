package com.frostloom.market.trade.web;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.CheckoutPreview;
import com.frostloom.market.trade.checkout.CheckoutService;
import com.frostloom.market.trade.checkout.PreviewLine;
import com.frostloom.market.trade.checkout.PreviewMerchantOrder;
import com.frostloom.market.trade.checkout.ShippingRate;
import com.frostloom.market.trade.order.Checkout;
import com.frostloom.market.trade.order.ShippingAddress;
import java.time.Instant;
import java.util.List;
import org.springframework.http.HttpStatus;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * Preview and confirm.
 *
 * <p>Preview freezes what the buyer is about to buy; confirm re-reads the live
 * offers and refuses if anything moved. The hash the preview returns is what
 * confirm compares against, so a client that skipped the preview has nothing to
 * confirm with.
 *
 * <p>The buyer is the verified principal. The request types accept
 * {@code subjectId} and ignore it.
 */
@RestController
// Gated on the same key as the wiring: without a datasource there is no
// service bean, and a controller that required one would fail the context.
// @ConditionalOnBean is not usable here — on a component-scanned controller
// it is evaluated before the configuration beans are registered, so it
// silently removes the endpoint even when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/checkout")
public class CheckoutController {

    private final CheckoutService checkouts;

    public CheckoutController(CheckoutService checkouts) {
        this.checkouts = checkouts;
    }

    /**
     * Builds the preview.
     *
     * <p>{@code cartVersion} is optional: a fresh page has not read the cart
     * yet, and the preview binds to whatever version it reads. A client that
     * does send one gets a stale refusal when the cart has since moved.
     *
     * <p>The shipping fee is never read from the request. It is the platform's
     * rate, and a client that could set it would be choosing the amount it
     * confirms; the preview and the checkout both use {@link ShippingRate}.
     */
    @PostMapping("/preview")
    public ResponseEntity<PreviewView> preview(PrincipalContext principal,
            @RequestBody PreviewRequest request) {
        CheckoutPreview preview = request.couponIds() == null || request.couponIds().isEmpty()
                ? checkouts.preview(principal.subjectId(), request.cartVersion(),
                        ShippingRate.standard(), request.beneficiaryWorkspaceId(),
                        request.addressId())
                : checkouts.previewWithCoupons(principal.subjectId(), request.cartVersion(),
                        request.couponIds(), ShippingRate.standard(), "preview",
                        request.beneficiaryWorkspaceId(), request.addressId());
        return ResponseEntity.ok(PreviewView.of(preview));
    }

    /**
     * Previews and confirms in one command.
     *
     * <p>This is the customer app's checkout: it holds a cart and an operation
     * id, not a preview hash. The preview is built and immediately confirmed
     * against itself, so the price the buyer sees is the price they pay, and the
     * operation id makes a retried click return the order it already made.
     *
     * <p>{@code cartId} is accepted for the client's benefit and not read: the
     * cart is scoped by the verified subject, and there is one cart per buyer.
     */
    @PostMapping
    public ResponseEntity<OrderView> checkout(PrincipalContext principal,
            @RequestBody CheckoutRequest request) {
        CheckoutPreview preview = checkouts.preview(principal.subjectId(), null,
                ShippingRate.standard(), request.beneficiaryWorkspaceId(), request.addressId());
        Checkout checkout = checkouts.confirm(principal.subjectId(), preview.previewId(),
                preview.hash(), request.operationId());
        return ResponseEntity.status(HttpStatus.CREATED).body(OrderView.of(checkout));
    }

    /**
     * Confirms the preview and writes the order.
     *
     * <p>{@code operationId} is the buyer's confirm command: a retried confirm
     * returns the checkout it already made.
     */
    @PostMapping("/confirm")
    public ResponseEntity<OrderView> confirm(PrincipalContext principal,
            @RequestBody ConfirmRequest request) {
        if (request.previewId() == null || request.previewId() <= 0) {
            throw new IllegalArgumentException("previewId must be positive");
        }
        Checkout checkout = checkouts.confirm(principal.subjectId(), request.previewId(),
                request.previewHash(), request.operationId());
        return ResponseEntity.status(HttpStatus.CREATED).body(OrderView.of(checkout));
    }

    /**
     * A preview request.
     *
     * <p>{@code shippingMethod} and {@code shippingFeeCents} are accepted so an
     * older client is not rejected for an unknown property, and are ignored:
     * the rate is the platform's. {@code beneficiaryWorkspaceId} optionally
     * selects which of the buyer's workspaces receives the entitlement; Billing
     * confirms membership and ownership before the selection is frozen.
     */
    public record PreviewRequest(Long cartVersion, List<Long> couponIds, String shippingMethod,
            long shippingFeeCents, String subjectId, Long beneficiaryWorkspaceId, Long addressId) {

        /** A request in the shape before shipping addresses were selectable. */
        public PreviewRequest(Long cartVersion, List<Long> couponIds, String shippingMethod,
                long shippingFeeCents, String subjectId, Long beneficiaryWorkspaceId) {
            this(cartVersion, couponIds, shippingMethod, shippingFeeCents, subjectId,
                    beneficiaryWorkspaceId, null);
        }

        /** A request in the original shape, with no workspace selection. */
        public PreviewRequest(Long cartVersion, List<Long> couponIds, String shippingMethod,
                long shippingFeeCents, String subjectId) {
            this(cartVersion, couponIds, shippingMethod, shippingFeeCents, subjectId, null, null);
        }

        /** A request with no coupons, for a client that predates them. */
        public PreviewRequest(Long cartVersion, String shippingMethod, long shippingFeeCents,
                String subjectId) {
            this(cartVersion, List.of(), shippingMethod, shippingFeeCents, subjectId, null, null);
        }
    }

    /**
     * A one-shot checkout command; {@code cartId} and {@code subjectId} are
     * ignored. {@code beneficiaryWorkspaceId} selects an authorized workspace.
     */
    public record CheckoutRequest(String cartId, String operationId, String subjectId,
            Long beneficiaryWorkspaceId, Long addressId) {

        /** A command before shipping addresses were selectable. */
        public CheckoutRequest(String cartId, String operationId, String subjectId,
                Long beneficiaryWorkspaceId) {
            this(cartId, operationId, subjectId, beneficiaryWorkspaceId, null);
        }

        /** A command in the original shape, with no workspace selection. */
        public CheckoutRequest(String cartId, String operationId, String subjectId) {
            this(cartId, operationId, subjectId, null, null);
        }
    }

    /** A confirm request. */
    public record ConfirmRequest(Long previewId, String previewHash, String operationId,
            String subjectId) {
    }

    /** A preview line, with its payable share and beneficiary workspace. */
    public record PreviewLineView(long lineId, long skuId, long productId, long shopId,
            long quantity, long unitPriceCents, long allocatedCents,
            long beneficiaryWorkspaceId) {
    }

    /** One merchant's share of the preview. */
    public record PreviewMerchantOrderView(long shopId, long payableCents, List<Long> lineIds) {
    }

    /** The preview as the client sees it. */
    public record PreviewView(long previewId, String hash, long payableCents, long discountCents,
            List<Long> couponIds, List<PreviewLineView> lines,
            List<PreviewMerchantOrderView> merchantOrders, Instant expiresAt,
            ShippingAddress shippingAddress) {

        static PreviewView of(CheckoutPreview preview) {
            return new PreviewView(preview.previewId(), preview.hash(), preview.payableCents(),
                    preview.discountCents(), preview.couponIds(),
                    preview.lines().stream().map(PreviewView::line).toList(),
                    preview.merchantOrders().stream().map(PreviewView::order).toList(),
                    preview.expiresAt(), preview.shippingAddress());
        }

        private static PreviewLineView line(PreviewLine line) {
            return new PreviewLineView(line.lineId(), line.skuId(), line.productId(), line.shopId(),
                    line.quantity(), line.unitPriceCents(), line.allocatedCents(),
                    line.beneficiaryWorkspaceId());
        }

        private static PreviewMerchantOrderView order(PreviewMerchantOrder order) {
            return new PreviewMerchantOrderView(order.shopId(), order.payableCents(),
                    order.lineIds());
        }
    }

    /**
     * The confirmed checkout, in the shape the order endpoints return.
     *
     * <p>{@code quoteVersion} is what the client names when it opens a payment:
     * paying a quote it did not confirm is exactly the stale-price charge the
     * version exists to refuse.
     *
     * <p>{@code status} is the stored one. A retried confirm returns the
     * checkout it already made, and that checkout may have been paid since;
     * answering a constant {@code PENDING_PAYMENT} would invite the buyer to
     * pay twice.
     */
    public record OrderView(long orderId, long payableCents, long quoteVersion, String status,
            List<Long> merchantOrderIds, ShippingAddress shippingAddress) {

        static OrderView of(Checkout checkout) {
            return new OrderView(checkout.checkoutId(), checkout.payableCents(),
                    checkout.quoteVersion(), checkout.status(), checkout.merchantOrders().stream()
                            .map(com.frostloom.market.trade.order.MerchantOrder::merchantOrderId)
                            .toList(), checkout.shippingAddress());
        }
    }
}
