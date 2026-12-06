package com.frostloom.market.trade.inventory;

import java.util.List;

/**
 * A read-only snapshot of one SKU's stock, plus every difference found.
 *
 * <p>This is a report, not a repair. It never writes: a reconciler that
 * "fixes" a discrepancy turns a bug into silent data loss, and the
 * discrepancy is the evidence a human needs to find the cause.
 *
 * @param differences human-readable names of each discrepancy, empty when the
 *     SKU is healthy
 */
public record InventoryReconciliationReport(
        long skuId,
        long available,
        long allocated,
        long reserved,
        long sold,
        long traceableTotal,
        List<String> differences) {

    public InventoryReconciliationReport {
        differences = List.copyOf(differences);
    }

    /** Whether the buckets sum to the traceable total. */
    public boolean conserved() {
        return available + allocated + reserved + sold == traceableTotal;
    }

    /** Whether the ledger's reserved bucket matches the HELD reservation rows. */
    public boolean reservationRowsMatch() {
        return differences.stream().noneMatch(d -> d.startsWith("reservation rows"));
    }
}
