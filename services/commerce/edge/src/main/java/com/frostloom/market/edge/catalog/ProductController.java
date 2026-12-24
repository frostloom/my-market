package com.frostloom.market.edge.catalog;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.catalog.Money;
import com.frostloom.market.catalog.Product;
import com.frostloom.market.catalog.ProductApplicationService;
import com.frostloom.market.catalog.ProductDraftCommand;
import com.frostloom.market.catalog.ProductStatus;
import com.frostloom.market.catalog.ProductVariant;
import com.frostloom.market.catalog.ProductVariantCommand;
import com.frostloom.market.catalog.ReviewDecision;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.pricing.PriceBook;
import com.frostloom.market.security.PrincipalContext;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.TreeMap;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.PutMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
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
        ProductDraftCommand command = new ProductDraftCommand(request.name(),
                request.spec() == null ? "" : request.spec(), request.aiProduct(),
                request.entitlementPlanRef(), kind, request.images(), request.attributes(),
                request.category());
        boolean onBehalf = request.shopId() > 0 && isOperator(principal);
        long productId = onBehalf
                ? products.createDraftOnBehalf(request.shopId(), command)
                : products.createDraft(principal.subjectId(), request.shopId(), command);
        prices.publish(productId, new Money(request.priceCents()), 0L);
        if (request.variants() != null) {
            for (VariantRequest variant : request.variants()) {
                ProductVariantCommand variantCommand = variantCommand(variant);
                if (onBehalf) {
                    products.addVariantOnBehalf(productId, variantCommand);
                } else {
                    products.addVariant(principal.subjectId(), productId, variantCommand);
                }
            }
        }
        return ResponseEntity.status(HttpStatus.CREATED).body(view(productId));
    }

    /** Adds one variant to an existing product and publishes its first price. */
    @PostMapping("/{productId}/variants")
    public ResponseEntity<VariantView> addVariant(PrincipalContext principal,
            @PathVariable long productId, @RequestBody VariantRequest request) {
        ProductVariantCommand command = variantCommand(request);
        ProductVariant saved = isOperator(principal)
                ? products.addVariantOnBehalf(productId, command)
                : products.addVariant(principal.subjectId(), productId, command);
        return ResponseEntity.status(HttpStatus.CREATED).body(variantView(saved));
    }

    private static ProductVariantCommand variantCommand(VariantRequest request) {
        if (request == null) {
            throw new IllegalArgumentException("variant is required");
        }
        return new ProductVariantCommand(request.variantKey(), request.name(), request.spec(),
                request.attributes(), request.priceCents(), request.sortOrder());
    }

    /** Edits a draft the caller's shop owns, at the version the editor read. */
    @PutMapping("/{productId}")
    public ResponseEntity<ProductView> update(PrincipalContext principal,
            @PathVariable long productId, @RequestBody UpdateProductRequest request) {
        EntitlementKind kind = request.entitlementKind() == null
                ? EntitlementKind.NONE : EntitlementKind.valueOf(request.entitlementKind());
        ProductDraftCommand command = new ProductDraftCommand(request.name(),
                request.spec() == null ? "" : request.spec(), request.aiProduct(),
                request.entitlementPlanRef(), kind, request.images(), request.attributes(),
                request.category());
        products.updateDraft(principal.subjectId(), productId, request.expectedVersion(), command);
        return ResponseEntity.ok(view(productId));
    }

    /**
     * All products grouped by category plus the filtered product rows, for the
     * platform operations view. Operators only.
     */
    @GetMapping("/operations")
    public ResponseEntity<OperationsView> operations(PrincipalContext principal,
            @RequestParam(required = false) String category,
            @RequestParam(required = false) String status,
            @RequestParam(required = false) String q) {
        requireOperator(principal);
        String categoryFilter = category == null ? "" : category.trim();
        ProductStatus statusFilter = parseStatus(status);
        String needle = q == null ? "" : q.trim().toLowerCase(Locale.ROOT);

        List<Product> all = products.allProducts();
        Map<String, long[]> counts = new TreeMap<>();
        for (Product product : all) {
            long[] bucket = counts.computeIfAbsent(product.category(), key -> new long[5]);
            bucket[0]++;
            switch (product.status()) {
                case PUBLISHED -> bucket[1]++;
                case PENDING_REVIEW -> bucket[2]++;
                case DRAFT -> bucket[3]++;
                case DELISTED -> bucket[4]++;
            }
        }
        List<CategorySummary> categories = counts.entrySet().stream()
                .map(entry -> new CategorySummary(entry.getKey(), entry.getValue()[0],
                        entry.getValue()[1], entry.getValue()[2], entry.getValue()[3],
                        entry.getValue()[4]))
                .toList();
        List<ProductView> matched = all.stream()
                .filter(product -> categoryFilter.isEmpty()
                        || product.category().equalsIgnoreCase(categoryFilter))
                .filter(product -> statusFilter == null || product.status() == statusFilter)
                .filter(product -> needle.isEmpty() || matchesOperations(product, needle))
                .map(this::view)
                .toList();
        return ResponseEntity.ok(new OperationsView(categories, matched, matched.size()));
    }

    private static ProductStatus parseStatus(String status) {
        if (status == null || status.isBlank()) {
            return null;
        }
        try {
            return ProductStatus.valueOf(status.trim().toUpperCase(Locale.ROOT));
        } catch (IllegalArgumentException unknown) {
            throw new IllegalArgumentException("unknown product status: " + status);
        }
    }

    private static boolean matchesOperations(Product product, String needle) {
        String id = String.valueOf(product.id());
        String shopId = String.valueOf(product.shopId());
        return contains(product.name(), needle) || contains(product.spec(), needle)
                || contains(product.category(), needle) || id.contains(needle)
                || shopId.contains(needle);
    }

    private static boolean contains(String value, String needle) {
        return value != null && value.toLowerCase(Locale.ROOT).contains(needle);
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

    /** The review queue, newest submissions last. Operators only. */
    @GetMapping("/review-queue")
    public ResponseEntity<List<ProductView>> reviewQueue(PrincipalContext principal) {
        requireOperator(principal);
        return ResponseEntity.ok(products.pendingReview().stream().map(this::view).toList());
    }

    /** Approves or rejects a pending product. Operators only. */
    @PostMapping("/{productId}/review")
    public ResponseEntity<ProductView> review(PrincipalContext principal, @PathVariable long productId,
            @RequestBody ReviewRequest request) {
        requireOperator(principal);
        if (request.decision() == null || request.decision().isBlank()) {
            throw new IllegalArgumentException("decision is required");
        }
        ReviewDecision decision;
        try {
            decision = ReviewDecision.valueOf(request.decision().trim());
        } catch (IllegalArgumentException unknown) {
            throw new IllegalArgumentException("unknown decision: " + request.decision());
        }
        products.review(productId, decision,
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

    private void requireOperator(PrincipalContext principal) {
        if (!isOperator(principal)) {
            throw new ForbiddenException(principal.subjectId()
                    + " is not a platform operator; only an operator may review a product");
        }
    }

    private static boolean isOperator(PrincipalContext principal) {
        return principal.roleSet().contains("platform-operator")
                || principal.roleSet().contains("admin");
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
        return view(product);
    }

    /**
     * The product as the store holds it, with the price as the price book holds
     * it.
     *
     * <p>The price is read, not taken from the command that may have produced
     * this response: a submit does not carry a price at all, and a create's
     * body is a request, not a fact. A product with no published price answers
     * zero, which is what "not an offer yet" looks like.
     */
    private ProductView view(Product product) {
        var price = prices.current(product.id()).orElse(PriceBook.PricePoint.UNPRICED);
        List<VariantView> variants = products.variants(product.id()).stream()
                .map(this::variantView)
                .toList();
        return new ProductView(product.id(), product.shopId(), product.name(), product.spec(),
                product.aiProduct(), product.entitlementPlanRef(), product.entitlementKind().name(),
                price.cents(), product.status().name(), product.version(), price.version(),
                product.images(), product.attributes(), product.category(), variants);
    }

    private VariantView variantView(ProductVariant variant) {
        var price = prices.current(variant.skuId()).orElse(PriceBook.PricePoint.UNPRICED);
        return new VariantView(variant.skuId(), variant.variantKey(), variant.name(),
                variant.spec(), variant.attributes(), price.cents(), price.version(),
                variant.sortOrder());
    }

    /**
     * The products a shop already has.
     *
     * <p>The merchant's console is the reader: it drafts, then reloads, and
     * without this read the draft it just made is unreachable. Membership is
     * checked by the service, which is also what drafting checks — one rule for
     * "this shop is mine", not two.
     */
    @GetMapping
    public ResponseEntity<List<ProductView>> list(PrincipalContext principal,
            @RequestParam long shopId) {
        return ResponseEntity.ok(products.myProducts(principal.subjectId(), shopId).stream()
                .map(this::view)
                .toList());
    }

    /** A draft command. {@code subjectId} is accepted and ignored. */
    public record CreateProductRequest(long shopId, String name, String spec, long priceCents,
            boolean aiProduct, String entitlementPlanRef, String entitlementKind, String subjectId,
            List<String> images, Map<String, String> attributes, String category,
            List<VariantRequest> variants) {

        /** A draft command with no detail media, attributes, category or variants. */
        public CreateProductRequest(long shopId, String name, String spec, long priceCents,
                boolean aiProduct, String entitlementPlanRef, String entitlementKind,
                String subjectId) {
            this(shopId, name, spec, priceCents, aiProduct, entitlementPlanRef, entitlementKind,
                    subjectId, List.of(), Map.of(), null, List.of());
        }

        /** A draft command with detail media and attributes, before categories and variants. */
        public CreateProductRequest(long shopId, String name, String spec, long priceCents,
                boolean aiProduct, String entitlementPlanRef, String entitlementKind,
                String subjectId, List<String> images, Map<String, String> attributes) {
            this(shopId, name, spec, priceCents, aiProduct, entitlementPlanRef, entitlementKind,
                    subjectId, images, attributes, null, List.of());
        }

        /** A draft command with detail media, attributes and category, before variants. */
        public CreateProductRequest(long shopId, String name, String spec, long priceCents,
                boolean aiProduct, String entitlementPlanRef, String entitlementKind,
                String subjectId, List<String> images, Map<String, String> attributes,
                String category) {
            this(shopId, name, spec, priceCents, aiProduct, entitlementPlanRef, entitlementKind,
                    subjectId, images, attributes, category, List.of());
        }
    }

    /** One additional SKU variant supplied when creating a product. */
    public record VariantRequest(String variantKey, String name, String spec,
            Map<String, String> attributes, long priceCents, int sortOrder) {
    }

    /** One SKU variant as the merchant console reads it. */
    public record VariantView(long skuId, String variantKey, String name, String spec,
            Map<String, String> attributes, long priceCents, long priceVersion, int sortOrder) {
    }

    /** A draft edit at the version the editor read. */
    public record UpdateProductRequest(long expectedVersion, String name, String spec,
            boolean aiProduct, String entitlementPlanRef, String entitlementKind,
            List<String> images, Map<String, String> attributes, String category) {

        /** A draft edit from before categories were added. */
        public UpdateProductRequest(long expectedVersion, String name, String spec,
                boolean aiProduct, String entitlementPlanRef, String entitlementKind,
                List<String> images, Map<String, String> attributes) {
            this(expectedVersion, name, spec, aiProduct, entitlementPlanRef, entitlementKind,
                    images, attributes, null);
        }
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
    public record ProductView(long productId, long shopId, String name, String spec,
            boolean aiProduct, String entitlementPlanRef, String entitlementKind, long priceCents,
            String status, long version, long priceVersion, List<String> images,
            Map<String, String> attributes, String category, List<VariantView> variants) {
    }

    /** One category's product counts for the platform operations view. */
    public record CategorySummary(String category, long total, long published, long pendingReview,
            long draft, long delisted) {
    }

    /** Category totals plus the filtered product list for platform operations. */
    public record OperationsView(List<CategorySummary> categories, List<ProductView> products,
            int total) {
    }
}
