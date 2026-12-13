package com.frostloom.market.trade.seckill;

/** Go's request to close one campaign allocation and return its unsold remainder. */
public record SeckillCampaignEndCommand(long activityId, long allocationId,
        long promotionVersion) {

    public SeckillCampaignEndCommand {
        if (activityId <= 0 || allocationId <= 0 || promotionVersion <= 0) {
            throw new IllegalArgumentException("campaign-end ids and version must be positive");
        }
    }
}
