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

    Checkout save(Checkout checkout, String subjectId, String idemKey);
}
