package com.frostloom.market.trade.web;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.checkout.OfferReader;
import java.util.List;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RequestMapping;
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

    /** The published offers, newest price version, in product-id order. */
    @GetMapping
    public ResponseEntity<List<ProductView>> list(PrincipalContext principal) {
        return ResponseEntity.ok(offers.sellable().stream().map(ProductView::of).toList());
    }

    /** One catalogue row, in the shape the customer client's type declares. */
    public record ProductView(long productId, long skuId, long shopId, String name,
            long priceCents) {

        static ProductView of(OfferReader.CatalogueEntry entry) {
            return new ProductView(entry.productId(), entry.skuId(), entry.shopId(), entry.name(),
                    entry.priceCents());
        }
    }
}
