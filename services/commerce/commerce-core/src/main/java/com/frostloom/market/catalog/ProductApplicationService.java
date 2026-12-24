package com.frostloom.market.catalog;

import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import com.frostloom.market.pricing.PriceRepository;
import java.util.List;
import java.util.NoSuchElementException;

/**
 * Product drafting, submission and review.
 *
 * <p>Catalog owns what a product <em>is</em> and whether it may be sold; it
 * does not own sellable stock. Trade asks for a {@link SellableOfferSnapshot}
 * and reserves inventory itself, so a catalog change cannot move stock and a
 * stock change cannot alter a price.
 */
public final class ProductApplicationService {

    private final CatalogRepository catalog;
    private final PriceRepository prices;

    public ProductApplicationService(CatalogRepository catalog, PriceRepository prices) {
        this.catalog = catalog;
        this.prices = prices;
    }

    /**
     * Creates a draft for a shop the subject is a member of.
     *
     * <p>An AI product must name the Billing plan it grants. Without the
     * reference the order would be a promise to deliver an entitlement that no
     * plan can fulfil, which fails only at fulfilment time — after the buyer has
     * paid.
     */
    public long createDraft(String subjectId, long shopId, ProductDraftCommand command) {
        if (!catalog.isMember(subjectId, shopId)) {
            throw new ForbiddenException(subjectId + " is not a member of shop " + shopId);
        }
        return saveDraft(shopId, command);
    }

    /**
     * Creates a draft for a shop without membership, for a verified platform
     * operator acting on the merchant's behalf. The shop must still exist.
     */
    public long createDraftOnBehalf(long shopId, ProductDraftCommand command) {
        if (!catalog.shopExists(shopId)) {
            throw new NoSuchElementException("unknown shop " + shopId);
        }
        return saveDraft(shopId, command);
    }

    private long saveDraft(long shopId, ProductDraftCommand command) {
        requireEntitlementPlan(command);
        return catalog.save(new Product(
                0L, shopId, command.name(), command.spec(), command.aiProduct(),
                command.entitlementPlanRef(), command.entitlementKind(), ProductStatus.DRAFT, 1L,
                command.images(), command.attributes(), command.category())).id();
    }

    private static void requireEntitlementPlan(ProductDraftCommand command) {
        if (command.aiProduct()
                && (command.entitlementPlanRef() == null || command.entitlementPlanRef().isBlank())) {
            throw new IllegalArgumentException("an AI product must name the entitlement plan it grants");
        }
    }

    /**
     * Edits a merchant's own draft while it is still a draft.
     *
     * <p>The version guard rejects a stale edit screen, and the status guard
     * keeps a submitted or published product immutable through this path:
     * changing an offer under review would review text nobody submitted.
     */
    public void updateDraft(String subjectId, long productId, long expectedVersion,
            ProductDraftCommand command) {
        Product product = catalog.findById(productId)
                .orElseThrow(() -> new NoSuchElementException("unknown product " + productId));
        if (!catalog.isMember(subjectId, product.shopId())) {
            throw new ForbiddenException(subjectId + " is not a member of shop " + product.shopId());
        }
        if (product.version() != expectedVersion) {
            throw new OptimisticLockException("product " + productId + " is at version "
                    + product.version() + ", editor saw " + expectedVersion);
        }
        if (product.status() != ProductStatus.DRAFT) {
            throw new IllegalStateException("product " + productId + " is " + product.status()
                    + "; only a DRAFT can be edited");
        }
        requireEntitlementPlan(command);
        catalog.save(new Product(product.id(), product.shopId(), command.name(), command.spec(),
                command.aiProduct(), command.entitlementPlanRef(), command.entitlementKind(),
                ProductStatus.DRAFT, product.version() + 1, command.images(),
                command.attributes(), command.category()));
    }

    /**
     * Adds one sellable variant to a product the subject's shop owns and
     * publishes its first price. A variant is a distinct SKU: it gets its own
     * price version and its own inventory row, while the product remains the
     * single catalogue entry buyers browse.
     */
    public ProductVariant addVariant(String subjectId, long productId,
            ProductVariantCommand command) {
        Product product = catalog.findById(productId)
                .orElseThrow(() -> new NoSuchElementException("unknown product " + productId));
        if (!catalog.isMember(subjectId, product.shopId())) {
            throw new ForbiddenException(subjectId + " is not a member of shop " + product.shopId());
        }
        return addVariantFor(product, command);
    }

    /** Adds a variant on behalf of a verified platform operator. */
    public ProductVariant addVariantOnBehalf(long productId, ProductVariantCommand command) {
        Product product = catalog.findById(productId)
                .orElseThrow(() -> new NoSuchElementException("unknown product " + productId));
        return addVariantFor(product, command);
    }

    private ProductVariant addVariantFor(Product product, ProductVariantCommand command) {
        if (product.status() == ProductStatus.DELISTED) {
            throw new IllegalStateException("product " + product.id()
                    + " is DELISTED; add variants to a draft or published product");
        }
        ProductVariant saved = catalog.saveVariant(product.id(), command);
        prices.publish(saved.skuId(), command.priceCents(), 0L);
        return saved;
    }

    /** The SKUs a product offers, default first. */
    public List<ProductVariant> variants(long productId) {
        return catalog.variantsFor(productId);
    }

    /**
     * Reads a product back.
     *
     * <p>Exposed so a controller can answer with the state its command left
     * behind rather than with a guess: the version the database now holds is
     * what the merchant's next command must name.
     */
    public Product find(long productId) {
        return catalog.findById(productId)
                .orElseThrow(() -> new NoSuchElementException("unknown product " + productId));
    }

    /**
     * Whether the subject runs the shop.
     *
     * <p>Exposed so a controller that acts on a product id — submit, reprice —
     * can check the membership of the shop the <em>product</em> belongs to,
     * which the caller did not name. Drafting already checks it in {@link
     * #createDraft}; the two must use one rule, so both read this.
     */
    public boolean isMember(String subjectId, long shopId) {
        return catalog.isMember(subjectId, shopId);
    }

    /**
     * The products a shop already has, for the merchant who runs it.
     *
     * <p>Membership is checked here rather than at the controller because the
     * shop id arrives in the query: a listing is a read of the merchant's own
     * workspace, and the workspace is the shop, not the caller.
     */
    public List<Product> myProducts(String subjectId, long shopId) {
        if (!catalog.isMember(subjectId, shopId)) {
            throw new ForbiddenException(subjectId + " is not a member of shop " + shopId);
        }
        return catalog.findByShop(shopId);
    }

    /** The products waiting for platform review, oldest first. */
    public List<Product> pendingReview() {
        return catalog.findByStatus(ProductStatus.PENDING_REVIEW);
    }

    /** Every product, oldest first, for the platform operations category view. */
    public List<Product> allProducts() {
        return catalog.findAll();
    }

    /** Moves a draft into the review queue; only a draft may be submitted. */    public void submit(long productId, long expectedVersion) {
        Product product = catalog.findById(productId)
                .orElseThrow(() -> new NoSuchElementException("unknown product " + productId));
        if (product.version() != expectedVersion) {
            throw new OptimisticLockException("product " + productId + " is at version "
                    + product.version() + ", submitter saw " + expectedVersion);
        }
        if (product.status() != ProductStatus.DRAFT) {
            throw new IllegalStateException("product " + productId + " is " + product.status()
                    + "; only a DRAFT can be submitted");
        }
        catalog.save(new Product(product.id(), product.shopId(), product.name(), product.spec(),
                product.aiProduct(), product.entitlementPlanRef(), product.entitlementKind(),
                ProductStatus.PENDING_REVIEW, product.version() + 1, product.images(),
                product.attributes(), product.category()));
    }

    /** Approves or rejects a pending product at the version the reviewer saw. */
    public void review(long productId, ReviewDecision decision, String operatorSubjectId, long expectedVersion) {
        Product product = catalog.findById(productId)
                .orElseThrow(() -> new NoSuchElementException("unknown product " + productId));
        if (product.version() != expectedVersion) {
            throw new OptimisticLockException("product " + productId + " is at version "
                    + product.version() + ", reviewer saw " + expectedVersion);
        }
        if (product.status() != ProductStatus.PENDING_REVIEW) {
            throw new IllegalStateException("product " + productId + " is " + product.status()
                    + "; only a PENDING_REVIEW product can be reviewed");
        }
        ProductStatus next = decision == ReviewDecision.APPROVE
                ? ProductStatus.PUBLISHED
                : ProductStatus.DELISTED;
        catalog.save(new Product(product.id(), product.shopId(), product.name(), product.spec(),
                product.aiProduct(), product.entitlementPlanRef(), product.entitlementKind(), next,
                product.version() + 1, product.images(), product.attributes(),
                product.category()));
    }
}
