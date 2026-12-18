package com.frostloom.market.trade.inventory;

import java.util.List;
import java.util.Optional;

/** Merchant-scoped stock read model and movement history. */
public interface ShopInventoryReader {

    List<StockRow> stockForShop(long shopId);

    Optional<StockRow> stockForSku(long shopId, long skuId);

    List<MovementRow> movements(long shopId, long skuId, int limit);

    record StockRow(long skuId, long productId, long shopId, String name, String status,
            long ordinaryAvailable, long seckillAllocated, long orderReserved, long sold,
            long returned, long traceableTotal, long version) {
    }

    record MovementRow(long id, String kind, long skuId, long quantity, String idemKey,
            Long referenceId, String occurredAt) {
    }
}
