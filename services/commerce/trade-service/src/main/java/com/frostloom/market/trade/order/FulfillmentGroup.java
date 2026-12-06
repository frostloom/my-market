package com.frostloom.market.trade.order;

import java.util.List;

/**
 * A fulfilment group: the unit a worker delivers as one.
 *
 * <p>Physical goods are shipped, AI credit is granted by Billing and a
 * subscription is activated — three different executors. Grouping by kind is
 * what keeps a physical fulfilment task from trying to post a credit.
 */
public record FulfillmentGroup(long groupId, String kind, List<Long> lineIds) {

    public FulfillmentGroup {
        lineIds = List.copyOf(lineIds);
    }
}
