package com.frostloom.market.edge.messaging;

import java.util.List;

/** Shared best-effort push events for Edge replicas. */
interface MessagingRealtimeEventStore {

    void append(String originId, String subjectId, String payloadJson, long createdAtMillis);

    List<StoredEvent> after(long id, int limit);

    long latestId();

    void deleteOlderThan(long cutoffMillis);

    record StoredEvent(long id, String originId, String subjectId, String payloadJson) {
    }
}
