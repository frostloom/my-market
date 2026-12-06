package com.frostloom.market.edge.catalog;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.Money;
import com.frostloom.market.catalog.Product;
import com.frostloom.market.catalog.ProductApplicationService;
import com.frostloom.market.catalog.ProductDraftCommand;
import com.frostloom.market.catalog.ReviewDecision;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.pricing.PriceBook;
import com.frostloom.market.security.PrincipalContext;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The merchant's products and prices.
 *
 * <p>Drafting and submitting are the merchant's actions: the actor is the
 * verified subject and the service checks membership of the shop in the body.
 * Review is the platform's: the {@code platform-operator} or {@code admin} role
 * is required, and it is read from the verified principal's realm roles.
 *
 * <p>Every mutating call names the version it read, so a stale screen loses
 * instead of overwriting. {@code subjectId} in a body is accepted and ignored.
 */
@RestController
// Gated on the same key as the wiring: without a datasource there is no
// service bean, and a controller that required one would fail the context.
// @ConditionalOnBean is not usable here — on a component-scanned controller
// it is evaluated before the configuration beans are registered, so it
// silently removes the endpoint even when the service exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/products")
public class ProductController {

    private final ProductApplicationService products;
    private final PriceBook prices;

    public ProductController(ProductApplicationService products, PriceBook prices) {
        this.products = products;
        this.prices = prices;
    }

    /**
     * Creates a draft and publishes its first price.
     *
     * <p>The price is published with the draft so the product is sellable the
     * moment it is approved: an approved product with no price is not an offer,
     * and a merchant would have to come back for a second step they were not
     * told about.
     */
    @PostMapping
    public ResponseEntity<ProductView> create(PrincipalContext principal,
            @RequestBody CreateProductRequest request) {
        EntitlementKind kind = request.entitlementKind() == null
                ? EntitlementKind.NONE : EntitlementKind.valueOf(request.entitlementKind());
        long productId = products.createDraft(principal.subjectId(), request.shopId(),
                new ProductDraftCommand(request.name(), request.spec() == null ? "" : request.spec(),
                        request.aiProduct(), request.entitlementPlanRef(), kind));
        long priceVersion = prices.publish(productId, new Money(request.priceCents()), 0L);
        return ResponseEntity.status(HttpStatus.CREATED)
                .body(new ProductView(productId, request.shopId(), request.name(), request.priceCents(),
                        "DRAFT", 1L, priceVersion));
    }

    /** Moves a draft into the review queue. */
    @PostMapping("/{productId}/submit")
    public ResponseEntity<ProductView> submit(PrincipalContext principal, @PathVariable long productId,
            @RequestBody VersionRequest request) {
        // The id is not a secret and the review queue is shared: without the
        // membership check a member of one shop could submit another shop's
        // draft, and the operator would review an offer its merchant never made.
        Product product = products.find(productId);
        requireMember(principal, product.shopId());
        products.submit(productId, request.expectedVersion());
        return ResponseEntity.ok(view(productId));
    }

    /** Approves or rejects a pending product. Operators only. */
    @PostMapping("/{productId}/review")
    public ResponseEntity<ProductView> review(PrincipalContext principal, @PathVariable long productId,
            @RequestBody ReviewRequest request) {
        if (!principal.roleSet().contains("platform-operator")
                && !principal.roleSet().contains("admin")) {
            throw new ForbiddenException(principal.subjectId()
                    + " is not a platform operator; only an operator may review a product");
        }
        products.review(productId, ReviewDecision.valueOf(request.decision()),
                principal.subjectId(), request.expectedVersion());
        return ResponseEntity.ok(view(productId));
    }

    /**
     * Publishes a new price version for a product the caller's shop owns.
     *
     * <p>This is its own endpoint, not a field on a product update: a price is
     * a versioned append, and the merchant may change it without touching the
     * product. {@code expectedVersion} is the price version the caller read, so
     * two screens editing one price do not both win.
     */
    @PostMapping("/prices")
    public ResponseEntity<PriceView> publishPrice(PrincipalContext principal,
            @RequestBody PriceRequest request) {
        Product product = products.find(request.skuId());
        requireMember(principal, product.shopId());
        long version = prices.publish(request.skuId(), new Money(request.priceCents()),
                request.expectedVersion());
        return ResponseEntity.ok(new PriceView(request.skuId(), request.priceCents(), version));
    }

    /**
     * Refuses a caller who does not run the shop the product belongs to.
     *
     * <p>Read from the product's own row, not from the request: the body names
     * the product being acted on, and the shop is a fact about it.
     */
    private void requireMember(PrincipalContext principal, long shopId) {
        if (!products.isMember(principal.subjectId(), shopId)) {
            throw new ForbiddenException(principal.subjectId() + " is not a member of shop " + shopId);
        }
    }

    /** Reads the stored product back; a guess would name a version that is not there. */
    private ProductView view(long productId) {
        var product = products.find(productId);
        return new ProductView(product.id(), product.shopId(), product.name(), 0L,
                product.status().name(), product.version(), 0L);
    }

    /** A draft command. {@code subjectId} is accepted and ignored. */
    public record CreateProductRequest(long shopId, String name, String spec, long priceCents,
            boolean aiProduct, String entitlementPlanRef, String entitlementKind, String subjectId) {
    }

    /** The version the caller read. */
    public record VersionRequest(long expectedVersion) {
    }

    /** A review decision at the version the reviewer saw. */
    public record ReviewRequest(String decision, long expectedVersion) {
    }

    /**
     * A price to publish, at the price version the caller read.
     *
     * <p>The SKU names the product it belongs to: this release sells one
     * product as one SKU. The shop is never in the body — it is read from the
     * product row.
     */
    public record PriceRequest(long skuId, long priceCents, long expectedVersion) {
    }

    /** The price as it is now, and the version the next edit must name. */
    public record PriceView(long skuId, long priceCents, long priceVersion) {
    }

    /** What the merchant sees back. */
    public record ProductView(long productId, long shopId, String name, long priceCents,
            String status, long version, long priceVersion) {
    }
}
