package com.frostloom.market.trade.web;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.CartLine;
import com.frostloom.market.trade.checkout.CartRepository;
import com.frostloom.market.trade.checkout.CartService;
import com.frostloom.market.trade.checkout.OfferReader;
import com.frostloom.market.trade.checkout.ShippingRate;
import java.util.List;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PatchMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The buyer's cart.
 *
 * <p>The buyer is the verified principal, never a request field. The request
 * types accept {@code subjectId} only so a client that sends one is not
 * rejected for an unknown property; the controllers never read it.
 *
 * <p>The view carries what the page renders — a product name, a unit price and
 * the payable total — and the cart's version. The name and the price are read
 * from the catalog at view time; the cart stores neither, so a price change is
 * visible before the buyer confirms rather than only at the preview. The
 * payable total uses the same flat shipping rate the preview will, so the
 * page's number does not change when the buyer clicks checkout.
 */
@RestController
// Gated on the same key as the wiring: without a datasource there is no
// service bean, and a controller that required one would fail the context.
// @ConditionalOnBean is not usable here — on a component-scanned controller
// it is evaluated before the configuration beans are registered, so it
// silently removes the endpoint even when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/cart")
public class CartController {

    private final CartService carts;
    private final CartRepository repository;
    private final OfferReader offers;

    public CartController(CartService carts, CartRepository repository, OfferReader offers) {
        this.carts = carts;
        this.repository = repository;
        this.offers = offers;
    }

    /** The buyer's cart as it stands. */
    @GetMapping
    public ResponseEntity<CartView> view(PrincipalContext principal) {
        return ResponseEntity.ok(viewOf(principal.subjectId()));
    }

    /**
     * Adds quantity of one SKU.
     *
     * <p>{@code operationId} is the client's command key: a retried add carries
     * the same key and is applied once.
     */
    @PostMapping("/lines")
    public ResponseEntity<CartView> add(PrincipalContext principal,
            @RequestBody AddLineRequest request) {
        String subject = principal.subjectId();
        long skuId = request.sku();
        long productId = request.product();
        if (skuId <= 0 || productId <= 0) {
            throw new IllegalArgumentException("skuId and productId must be positive");
        }
        SellableOfferSnapshot offer = offers.offerFor(skuId)
                .orElseThrow(() -> new IllegalArgumentException(
                        "sku " + skuId + " is not sellable"));
        if (offer.productId() != productId) {
            throw new IllegalArgumentException(
                    "sku " + skuId + " does not belong to product " + productId);
        }
        java.util.Optional<OfferReader.CatalogueEntry> entry = offers.sellable(productId);
        long shopId;
        if (entry.isPresent()) {
            shopId = entry.get().shopId();
        } else if (offers.sellable().isEmpty()) {
            // Test or priced-only readers that have no catalogue rows.
            shopId = request.shop();
        } else {
            shopId = 0;
        }
        if (shopId <= 0) {
            throw new IllegalArgumentException("shopId must be positive");
        }
        carts.add(subject, offer.skuId(), offer.productId(), shopId, request.quantity(),
                request.operationId());
        return ResponseEntity.ok(viewOf(subject));
    }

    /** Sets a line's quantity; zero removes it. */
    @PatchMapping("/lines/{skuId}")
    public ResponseEntity<CartView> setQuantity(PrincipalContext principal,
            @PathVariable long skuId, @RequestBody SetQuantityRequest request) {
        String subject = principal.subjectId();
        if (request.quantity() == null) {
            throw new IllegalArgumentException("quantity is required");
        }
        carts.setQuantity(subject, skuId, request.quantity());
        return ResponseEntity.ok(viewOf(subject));
    }

    /** Removes a line; removing one that is not there is a no-op. */
    @DeleteMapping("/lines/{skuId}")
    public ResponseEntity<CartView> remove(PrincipalContext principal, @PathVariable long skuId) {
        String subject = principal.subjectId();
        carts.remove(subject, skuId);
        return ResponseEntity.ok(viewOf(subject));
    }

    /**
     * The cart with display fields.
     *
     * <p>A line whose SKU is no longer sellable is still shown, at zero price,
     * rather than dropped: a silently disappearing line is a purchase the buyer
     * thinks they are making and is not. The preview is where it is refused,
     * with a reason.
     */
    private CartView viewOf(String subject) {
        List<CartLine> cartLines = repository.linesFor(subject);
        List<SellableOfferSnapshot> resolved = new java.util.ArrayList<>();
        List<LineView> lines = new java.util.ArrayList<>();
        for (CartLine line : cartLines) {
            SellableOfferSnapshot offer = offers.offerFor(line.skuId()).orElse(null);
            resolved.add(offer);
            lines.add(lineOf(line, offer));
        }
        long goods = lines.stream().mapToLong(line -> line.unitPriceCents() * line.quantity()).sum();
        boolean allDigital = !resolved.isEmpty() && resolved.stream()
                .allMatch(offer -> offer != null
                        && offer.entitlementKind() != EntitlementKind.NONE);
        long shipping = resolved.isEmpty() || allDigital ? 0L : ShippingRate.FLAT_FEE_CENTS;
        return new CartView(subject, subject, repository.versionFor(subject), lines, shipping,
                goods + shipping);
    }

    /**
     * One line, with the id the page uses as its key.
     *
     * <p>The line's identity in this release is its SKU: one SKU is one line,
     * and the page only needs a stable key to render the list. It is a string
     * because that is the shape the client's type declares.
     */
    private LineView lineOf(CartLine line, SellableOfferSnapshot offer) {
        String name = offers.nameFor(line.skuId()).orElse("SKU " + line.skuId());
        return new LineView(String.valueOf(line.skuId()), line.skuId(), line.productId(),
                line.shopId(), line.quantity(), offer == null ? 0L : offer.priceCents(), name);
    }

    /**
     * One cart line as the client sees it.
     *
     * <p>The price is the catalog's current one, not a stored one: the cart is
     * not a quote, and the amount the buyer agrees to is the one the preview
     * freezes.
     */
    public record LineView(String lineId, long skuId, long productId, long shopId, long quantity,
            long unitPriceCents, String productName) {
    }

    /**
     * The whole cart.
     *
     * <p>{@code cartId} is the buyer: there is one cart per buyer, and the
     * client hands the id back on checkout only so the command is
     * self-describing — the server scopes by the verified subject and never
     * reads it. {@code cartVersion} is what a preview binds to.
     */
    public record CartView(String cartId, String subjectId, long cartVersion, List<LineView> lines,
            long shippingCents, long payableCents) {
    }

    /**
     * An add command.
     *
     * <p>This release sells one product as one SKU, so a client that names only
     * a product id gets a line whose SKU is that product. {@code subjectId} is
     * accepted and ignored.
     */
    public record AddLineRequest(Long skuId, Long productId, Long shopId, int quantity,
            String operationId, String subjectId) {

        long sku() {
            return skuId != null ? skuId : productId != null ? productId : 0L;
        }

        long product() {
            return productId != null ? productId : sku();
        }

        long shop() {
            return shopId != null ? shopId : 0L;
        }
    }

    /** A quantity change; zero removes the line, omission is invalid. */
    public record SetQuantityRequest(Integer quantity, String subjectId) {
    }
}
