package com.frostloom.market.catalog;

import java.util.List;
import java.util.Optional;

/** Persistence port for products and the membership check that guards drafting. */
public interface CatalogRepository {

    boolean isMember(String subjectId, long shopId);

    /** Whether the shop exists, for an operator drafting on its behalf. */
    boolean shopExists(long shopId);

    Product save(Product product);

    Optional<Product> findById(long id);

    int countProductsFor(long shopId);

    /**
     * One shop's products, oldest first.
     *
     * <p>Scoped by shop because a draft is an unannounced offer: the merchant's
     * own console is the only reader, and it never sees another shop's rows.
     */
    List<Product> findByShop(long shopId);

    /** Products submitted for platform review, oldest first. */
    List<Product> findByStatus(ProductStatus status);

    /** Every product, oldest first, for the platform operations category view. */
    List<Product> findAll();

    /**
     * The immutable offer Trade may order from, or empty when the product is
     * not published or has no price. Trade copies this snapshot into the order;
     * it must never re-read the live price.
     */
    Optional<SellableOfferSnapshot> sellableOffer(long productId, long skuId);

    /** The product's SKUs, default first. Empty for readers that do not model variants. */
    default List<ProductVariant> variantsFor(long productId) {
        return List.of();
    }

    /** Adds one SKU to an existing product and returns it with its assigned SKU id. */
    default ProductVariant saveVariant(long productId, ProductVariantCommand command) {
        throw new UnsupportedOperationException("this catalog repository does not support variants");
    }
}
