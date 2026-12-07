package com.frostloom.market.trade.checkout;

import java.util.ArrayList;
import java.util.List;

/**
 * Distributes a total across lines so the parts sum to exactly the whole.
 *
 * <p>The total is the goods plus the shipping fee; shipping is a per-checkout
 * cost, so it is spread over the lines by their goods value rather than added
 * to one of them. Integer division leaves a remainder of at most
 * {@code lines - 1} fen, and that remainder is given out one fen at a time in
 * line-id order — a stable, reproducible rule that does not depend on hash
 * order, map iteration or which thread allocated first.
 *
 * <p>The alternative — letting one line absorb the tail — is what the stub did,
 * and it fails whenever the total changes after the preview, because the line
 * that took the tail is no longer the same line. A stable rule means the same
 * basket always produces the same allocation.
 */
final class Allocator {

    private Allocator() {
    }

    /**
     * Allocates {@code shippingCents} across {@code goodsCents}.
     *
     * @param goodsCents each line's own goods value, in line-id order
     * @param shippingCents the checkout's shipping fee
     * @return each line's allocation, in the same order, summing to
     *     {@code sum(goods) + shipping}
     */
    static long[] allocate(long[] goodsCents, long shippingCents) {
        long[] allocated = new long[goodsCents.length];
        long goodsTotal = 0;
        for (long goods : goodsCents) {
            goodsTotal += goods;
        }
        if (goodsTotal == 0) {
            // No goods value to weight by: split the shipping evenly, giving the
            // remainder to the earliest lines. Zero lines is a caller error.
            if (goodsCents.length == 0) {
                throw new IllegalArgumentException("cannot allocate across zero lines");
            }
            long each = shippingCents / goodsCents.length;
            long remainder = shippingCents - each * goodsCents.length;
            for (int i = 0; i < goodsCents.length; i++) {
                allocated[i] = each + (i < remainder ? 1 : 0);
            }
            return allocated;
        }

        long assigned = 0;
        for (int i = 0; i < goodsCents.length; i++) {
            // Weighted share of the shipping, floored; the remainder is handed
            // out below.
            allocated[i] = goodsCents[i] + shippingCents * goodsCents[i] / goodsTotal;
            assigned += allocated[i];
        }
        long remainder = goodsTotal + shippingCents - assigned;
        // The remainder is at most lines - 1: one fen per line, in line order.
        for (int i = 0; i < remainder; i++) {
            allocated[i]++;
        }
        return allocated;
    }

    /**
     * Allocates the payable total across the lines, including a discount.
     *
     * <p>The discount is taken off before the shipping is spread, so the line
     * allocations sum to what the buyer actually pays. It is spread by goods
     * value too, and never more than the goods: a coupon larger than the basket
     * would otherwise make a line negative, and a refund from a negative
     * allocation would return money the buyer never paid.
     *
     * @param goodsCents each line's own goods value, in line-id order
     * @param shippingCents the checkout's shipping fee
     * @param discountCents the coupon discount, already capped at the goods value
     * @return each line's allocation, in the same order, summing to
     *     {@code sum(goods) + shipping - discount}
     */
    static long[] allocate(long[] goodsCents, long shippingCents, long discountCents) {
        if (discountCents < 0) {
            throw new IllegalArgumentException("a discount cannot be negative");
        }
        long goodsTotal = 0;
        for (long goods : goodsCents) {
            goodsTotal += goods;
        }
        if (discountCents > goodsTotal) {
            throw new IllegalArgumentException("discount " + discountCents
                    + " exceeds the goods value " + goodsTotal);
        }
        if (discountCents == 0) {
            return allocate(goodsCents, shippingCents);
        }
        long[] discounted = new long[goodsCents.length];
        long taken = 0;
        for (int i = 0; i < goodsCents.length; i++) {
            // The discount is weighted the same way as the shipping, floored;
            // the remainder is handed out below so the sum stays exact.
            long share = goodsTotal == 0 ? 0 : discountCents * goodsCents[i] / goodsTotal;
            discounted[i] = goodsCents[i] - share;
            taken += share;
        }
        long remainder = discountCents - taken;
        for (int i = 0; i < remainder; i++) {
            discounted[i]--;
        }
        return allocate(discounted, shippingCents);
    }

    /** Convenience over {@link #allocate(long[], long)} returning a boxed list. */
    static List<Long> allocateList(List<Long> goodsCents, long shippingCents) {
        long[] values = new long[goodsCents.size()];
        for (int i = 0; i < values.length; i++) {
            values[i] = goodsCents.get(i);
        }
        long[] result = allocate(values, shippingCents);
        List<Long> boxed = new ArrayList<>(result.length);
        for (long value : result) {
            boxed.add(value);
        }
        return boxed;
    }
}
