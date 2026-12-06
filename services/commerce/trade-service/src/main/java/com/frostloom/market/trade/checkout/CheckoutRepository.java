package com.frostloom.market.trade.checkout;

import com.frostloom.market.trade.order.Checkout;
import java.util.Optional;

/** Persistence port for previews and confirmed checkouts. */
public interface CheckoutRepository {

    long nextId();

    /** Stores a preview so confirm can find it, including from another instance. */
    void savePreview(long previewId, PreviewSnapshot snapshot);

    Optional<PreviewSnapshot> findPreview(long previewId);

    Optional<Checkout> findByIdemKey(String subjectId, String idemKey);

    /**
     * Writes the checkout and everything it carries, in one transaction.
     *
     * @param quoteVersion the version the buyer agreed to; a payment binds to
     *     it and an older one is refused
     * @param shipping the shipping choice the buyer agreed to; the checkout
     *     stores its method and fee, so a later rate change cannot rewrite what
     *     the buyer saw
     * @return the stored checkout, with the ids the database assigned
     */
    Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
            ShippingSelection shipping);
}
