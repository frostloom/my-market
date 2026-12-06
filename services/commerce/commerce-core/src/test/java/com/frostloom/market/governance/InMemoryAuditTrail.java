package com.frostloom.market.governance;

import java.util.ArrayList;
import java.util.List;

/**
 * The audit trail, in memory, for the service-level tests.
 *
 * <p>Audit is a port rather than a side effect of the services because the
 * database is the authority for it too: a platform action that cannot record
 * who took it is a platform action that did not happen. The fake keeps the
 * same shape as the table — append-only entries keyed by object.
 */
public final class InMemoryAuditTrail implements AuditTrail {

    private final List<Entry> entries = new ArrayList<>();

    @Override
    public void record(Entry entry) {
        entries.add(entry);
    }

    @Override
    public List<Entry> entriesFor(String objectType, long objectId) {
        return entries.stream()
                .filter(e -> e.objectType().equals(objectType) && e.objectId() == objectId)
                .toList();
    }

    public List<String> actionsFor(String objectType, long objectId) {
        return entriesFor(objectType, objectId).stream().map(Entry::action).toList();
    }
}
