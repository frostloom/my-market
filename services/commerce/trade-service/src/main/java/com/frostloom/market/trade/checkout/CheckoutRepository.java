package com.frostloom.market.trade.checkout;

import com.frostloom.market.trade.order.Checkout;
import com.frostloom.market.trade.order.ShippingAddress;
import java.util.Optional;

/** Persistence port for previews and confirmed checkouts. */
public interface CheckoutRepository {

    long nextId();

    /** Stores a preview so confirm can find it, including from another instance. */
    void savePreview(long previewId, PreviewSnapshot snapshot);

    Optional<PreviewSnapshot> findPreview(long previewId);

    /** Atomically marks a preview consumed; false when it was already used. */
    boolean consumePreview(long previewId, String subjectId);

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

    /**
     * Writes the checkout together with the stock holds its lines took, in one
     * transaction.
     *
     * <p>The hold's idempotency key is the buyer's confirm command, which a
     * settlement — arriving from the provider's callback — never saw. These
     * rows are how payment finds the holds to commit, and how a close finds the
     * ones to release; without them the stock is held forever. They commit with
     * the checkout, so an order always has its holds and a failed confirm has
     * neither.
     *
     * @param reservationByLine the reservation each order line took, keyed by
     *     line id
     */
    Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
            ShippingSelection shipping, java.util.Map<Long, Long> reservationByLine);

    /**
     * Writes the checkout with its stock holds and the coupon discount it took,
     * in one transaction.
     *
     * <p>The discount is stored on the checkout, not re-derived at payment: the
     * quote a payment binds to must be the discounted one, and a checkout that
     * only remembered its coupons would charge full price to a buyer who was
     * promised a discount.
     *
     * @param discountCents what the coupons took off the payable amount
     * @param couponIds the coupons locked for this checkout, recorded on the
     *     checkout so a refund can decide whether to compensate
     */
    Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
            ShippingSelection shipping, java.util.Map<Long, Long> reservationByLine,
            long discountCents, java.util.List<Long> couponIds);

    /** Writes the checkout including its frozen shipping address snapshot. */
    default Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
            ShippingSelection shipping, java.util.Map<Long, Long> reservationByLine,
            long discountCents, java.util.List<Long> couponIds, ShippingAddress shippingAddress) {
        return save(checkout, subjectId, idemKey, quoteVersion, shipping, reservationByLine,
                discountCents, couponIds);
    }

    /**
     * Writes the checkout with its shipping address and each coupon's frozen
     * compensation rule. The snapshot is the rule that applied when the buyer
     * confirmed; a later template edit does not rewrite what the order is owed.
     */
    default Checkout save(Checkout checkout, String subjectId, String idemKey, long quoteVersion,
            ShippingSelection shipping, java.util.Map<Long, Long> reservationByLine,
            long discountCents, java.util.List<Long> couponIds, ShippingAddress shippingAddress,
            java.util.Map<Long, Boolean> couponCompensationRules) {
        return save(checkout, subjectId, idemKey, quoteVersion, shipping, reservationByLine,
                discountCents, couponIds, shippingAddress);
    }
}
