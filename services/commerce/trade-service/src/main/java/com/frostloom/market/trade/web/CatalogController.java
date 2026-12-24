package com.frostloom.market.trade.web;

import com.frostloom.market.catalog.EntitlementKind;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.OfferReader;
import java.util.Comparator;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.NoSuchElementException;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/**
 * The catalogue a buyer browses before adding to a cart.
 *
 * <p>Read-only and scoped by the verified principal only in the sense that a
 * caller must be signed in — every buyer sees the same published offers. The
 * list is built from the same offer rule the preview uses, so a product shown
 * here is one the preview will price, and one missing here is one the preview
 * would refuse.
 *
 * <p>The path is {@code /api/catalog/products} because that is what the
 * customer app's client already calls; the catalog's own write endpoints stay
 * on the edge, which owns the merchant's product commands.
 */
@RestController
// Gated on the same key as the wiring: without a datasource there is no
// reader bean, and a controller that required one would fail the context.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/catalog/products")
public class CatalogController {

    private final OfferReader offers;

    public CatalogController(OfferReader offers) {
        this.offers = offers;
    }

    /**
     * The published offers, newest price version.
     *
     * <p>Supports the list page's search ({@code q} over name, spec, category and
     * shop), shop filter, category filter, entitlement-kind filter, sort and
     * offset/limit slice. The response stays a JSON array for existing clients;
     * {@code X-Total-Count} carries the count before slicing so a paged list can
     * render its pager.
     */
    @GetMapping
    public ResponseEntity<List<ProductView>> list(PrincipalContext principal,
            @RequestParam(required = false) String q,
            @RequestParam(required = false) Long shopId,
            @RequestParam(required = false) String category,
            @RequestParam(required = false) String kind,
            @RequestParam(required = false) String sort,
            @RequestParam(required = false) Integer limit,
            @RequestParam(required = false) Integer offset) {
        if (shopId != null && shopId <= 0) {
            throw new IllegalArgumentException("shopId must be positive");
        }
        if (limit != null && (limit <= 0 || limit > 100)) {
            throw new IllegalArgumentException("limit must be between 1 and 100");
        }
        if (offset != null && offset < 0) {
            throw new IllegalArgumentException("offset must not be negative");
        }
        EntitlementKind kindFilter = parseKind(kind);
        String categoryFilter = category == null ? "" : category.trim();
        if (categoryFilter.length() > 32) {
            throw new IllegalArgumentException("category must be at most 32 characters");
        }
        Comparator<OfferReader.CatalogueEntry> order = orderOf(sort);
        String needle = q == null ? "" : q.trim().toLowerCase(Locale.ROOT);

        List<OfferReader.CatalogueEntry> matched = offers.sellable().stream()
                .filter(entry -> shopId == null || entry.shopId() == shopId)
                .filter(entry -> kindFilter == null || entry.entitlementKind() == kindFilter)
                .filter(entry -> categoryFilter.isEmpty()
                        || entry.category().equalsIgnoreCase(categoryFilter))
                .filter(entry -> needle.isEmpty() || matches(entry, needle))
                .sorted(order)
                .toList();
        int from = offset == null ? 0 : Math.min(offset, matched.size());
        int to = limit == null ? matched.size() : Math.min(from + limit, matched.size());
        return ResponseEntity.ok()
                .header("X-Total-Count", String.valueOf(matched.size()))
                .body(matched.subList(from, to).stream()
                        .map(entry -> ProductView.of(entry, offers.variantsFor(entry.productId())))
                        .toList());
    }

    /** One published offer by product id, for the product detail page. */
    @GetMapping("/{productId}")
    public ResponseEntity<ProductView> detail(@PathVariable long productId) {
        if (productId <= 0) {
            throw new IllegalArgumentException("productId must be positive");
        }
        return offers.sellable(productId)
                .map(entry -> ResponseEntity.ok(ProductView.of(entry, offers.variantsFor(productId))))
                .orElseThrow(() -> new NoSuchElementException(
                        "product " + productId + " is not available"));
    }

    private static EntitlementKind parseKind(String kind) {
        if (kind == null || kind.isBlank()) {
            return null;
        }
        try {
            return EntitlementKind.valueOf(kind.trim().toUpperCase(Locale.ROOT));
        } catch (IllegalArgumentException unknown) {
            throw new IllegalArgumentException("unknown entitlement kind: " + kind);
        }
    }

    private static Comparator<OfferReader.CatalogueEntry> orderOf(String sort) {
        if (sort == null || sort.isBlank() || "default".equalsIgnoreCase(sort)
                || "id".equalsIgnoreCase(sort)) {
            return Comparator.comparingLong(OfferReader.CatalogueEntry::productId);
        }
        return switch (sort.trim().toLowerCase(Locale.ROOT)) {
            case "newest" -> Comparator.comparingLong(
                    OfferReader.CatalogueEntry::productId).reversed();
            case "price_asc" -> Comparator.comparingLong(
                    OfferReader.CatalogueEntry::priceCents)
                    .thenComparingLong(OfferReader.CatalogueEntry::productId);
            case "price_desc" -> Comparator.comparingLong(
                    OfferReader.CatalogueEntry::priceCents).reversed()
                    .thenComparingLong(OfferReader.CatalogueEntry::productId);
            default -> throw new IllegalArgumentException("unknown sort: " + sort);
        };
    }

    private static boolean matches(OfferReader.CatalogueEntry entry, String needle) {
        return contains(entry.name(), needle) || contains(entry.spec(), needle)
                || contains(entry.category(), needle) || contains(entry.shopName(), needle);
    }

    private static boolean contains(String value, String needle) {
        return value != null && value.toLowerCase(Locale.ROOT).contains(needle);
    }

    /** One SKU option of a product. */
    public record VariantView(long skuId, String name, String spec,
            Map<String, String> attributes, long priceCents, long priceVersion,
            long availableStock, int sortOrder) {
        static VariantView of(OfferReader.CatalogueVariant variant) {
            String name = variant.name() == null || variant.name().isBlank()
                    ? "默认规格" : variant.name();
            return new VariantView(variant.skuId(), name, variant.spec(),
                    variant.attributes(), variant.priceCents(), variant.priceVersion(),
                    variant.availableStock(), variant.sortOrder());
        }
    }

    /** One catalogue row, in the shape the customer client renders. */
    public record ProductView(long productId, long skuId, long shopId, long merchantId,
            String shopName, String name,
            String spec, boolean aiProduct, String entitlementKind, String entitlementPlanRef,
            long priceCents, long priceVersion, long availableStock, long productVersion,
            List<String> images, Map<String, String> attributes, String category,
            List<VariantView> variants) {

        static ProductView of(OfferReader.CatalogueEntry entry,
                List<OfferReader.CatalogueVariant> variantEntries) {
            String planRef = entry.entitlementPlanRef() == null ? "" : entry.entitlementPlanRef();
            List<VariantView> variants = variantEntries == null ? List.of()
                    : variantEntries.stream().map(VariantView::of).toList();
            if (variants.isEmpty()) {
                variants = List.of(new VariantView(entry.skuId(), "默认规格", entry.spec(),
                        entry.attributes(), entry.priceCents(), entry.priceVersion(),
                        entry.availableStock(), 0));
            }
            return new ProductView(entry.productId(), entry.skuId(), entry.shopId(),
                    entry.merchantId(), entry.shopName(), entry.name(), entry.spec(), entry.aiProduct(),
                    entry.entitlementKind().name(), planRef,
                    entry.priceCents(), entry.priceVersion(), entry.availableStock(),
                    entry.productVersion(), entry.images(), entry.attributes(), entry.category(),
                    variants);
        }
    }
}
