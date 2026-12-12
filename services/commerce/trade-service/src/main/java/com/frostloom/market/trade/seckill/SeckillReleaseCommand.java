package com.frostloom.market.trade.seckill;

/** Go's request to release one accepted seckill reservation. */
public record SeckillReleaseCommand(String reservationId, String reason) {

    public SeckillReleaseCommand {
        if (reservationId == null || reservationId.isBlank()) {
            throw new IllegalArgumentException("reservationId must not be blank");
        }
        if (!"ACTIVE_CAMPAIGN".equals(reason) && !"CAMPAIGN_ENDED".equals(reason)) {
            throw new IllegalArgumentException("unknown seckill release reason: " + reason);
        }
    }
}
