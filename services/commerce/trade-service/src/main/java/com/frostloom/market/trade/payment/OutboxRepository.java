package com.frostloom.market.trade.payment;

import com.frostloom.market.trade.messaging.outbox.OutboxEvent;

/** Persistence port for the outbox. */
public interface OutboxRepository {

    void enqueue(OutboxEvent event);

    int countByAggregate(long aggregateId);

    int countByType(String eventType);
}
