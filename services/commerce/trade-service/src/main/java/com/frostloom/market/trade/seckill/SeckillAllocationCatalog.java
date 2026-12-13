package com.frostloom.market.trade.seckill;

/** Maps Go's campaign allocation id to Trade's inventory allocation id. */
public interface SeckillAllocationCatalog {

    long prepare(SeckillPromotionPrepareCommand command);

    long resolve(long activityId, long externalAllocationId);
}
