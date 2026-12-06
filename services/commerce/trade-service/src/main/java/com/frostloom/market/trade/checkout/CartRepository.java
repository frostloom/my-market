package com.frostloom.market.trade.checkout;

import java.util.List;

/** A buyer's cart, scoped by subject. */
public interface CartRepository {

    List<CartLine> linesFor(String subjectId);

    /** A monotonically increasing version; a changed cart must change it. */
    long versionFor(String subjectId);
}
