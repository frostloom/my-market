package com.frostloom.market.trade.seckill;

/** Go's frozen request to allocate Trade inventory for one campaign. */
public record SeckillPromotionPrepareCommand(long activityId, long externalAllocationId,
        long skuId, long quantity, long promotionVersion) {

    public SeckillPromotionPrepareCommand {
        if (activityId <= 0 || externalAllocationId <= 0 || skuId <= 0 || quantity <= 0
                || promotionVersion <= 0) {
            throw new IllegalArgumentException("promotion-prepare ids and quantity must be positive");
        }
    }
}
