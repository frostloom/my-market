package com.frostloom.market.trade.aftersale;

import java.util.ArrayList;
import java.util.List;

/**
 * Splits a line's paid amount across its units, deterministically.
 *
 * <p>A partial refund is by quantity, but money is by unit, and a line's paid
 * amount does not always divide evenly: a 10 000-fen line of three units pays
 * 3333, 3333 and 3334. The split must be stable — the same line always gives
 * the same unit the same amount — or two refunds of one unit each could return
 * different money for identical goods, and the cumulative total could disagree
 * with a single full refund.
 *
 * <p>The rule is the one the checkout's allocation already uses: give each unit
 * the floor, and hand the remainder out one fen at a time in unit order. The
 * first {@code remainder} units therefore carry one extra fen.
 */
public final class RefundAllocation {

    private RefundAllocation() {
    }

    /**
     * The per-unit amounts for a line, in unit order.
     *
     * @param linePaidCents the line's paid amount, from its confirm-time snapshot
     * @param quantity      the line's quantity
     */
    public static List<Long> perUnit(long linePaidCents, long quantity) {
        if (quantity <= 0) {
            throw new IllegalArgumentException("a line must have at least one unit");
        }
        if (linePaidCents < 0) {
            throw new IllegalArgumentException("a line's paid amount must not be negative");
        }
        long base = linePaidCents / quantity;
        long remainder = linePaidCents % quantity;
        List<Long> units = new ArrayList<>((int) quantity);
        for (long unit = 0; unit < quantity; unit++) {
            units.add(base + (unit < remainder ? 1 : 0));
        }
        return units;
    }

    /**
     * The amount to refund for {@code units} starting after {@code alreadyRefunded}
     * units have been refunded.
     *
     * <p>Computing the refund as the sum of the specific units being refunded —
     * rather than {@code quantity × unit price} — is what makes several partial
     * refunds add up to exactly the same total as one full refund.
     */
    public static long refundFor(long linePaidCents, long quantity, long alreadyRefunded, long units) {
        if (alreadyRefunded < 0 || units <= 0) {
            throw new IllegalArgumentException("a refund must cover at least one unit");
        }
        if (alreadyRefunded + units > quantity) {
            throw new IllegalArgumentException("refund of " + units + " units after " + alreadyRefunded
                    + " exceeds the line's " + quantity + " units");
        }
        List<Long> perUnit = perUnit(linePaidCents, quantity);
        long total = 0;
        for (long unit = alreadyRefunded; unit < alreadyRefunded + units; unit++) {
            total += perUnit.get((int) unit);
        }
        return total;
    }
}
