package com.frostloom.market.trade.fulfillment;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.ForbiddenException;
import com.frostloom.market.merchant.OptimisticLockException;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The platform's fulfilment queue.
 *
 * <p>The worker retries on its own until a unit's attempts run out; after that
 * it is FAILED and nothing looks at it again. These pin the rules that make the
 * operator's screen safe: only the platform may read or revive a unit, a retry
 * names the version it read, a resolved unit cannot be reopened, and every
 * retry leaves an audit entry.
 *
 * <p>Each test names the production change that would make it fail.
 */
class FulfillmentQueueServiceTest {

    private static final Clock CLOCK =
            Clock.fixed(Instant.parse("2026-12-09T10:00:00Z"), ZoneOffset.UTC);
    private static final Actor OPERATOR = new Actor("operator-1", true);
    private static final Actor MERCHANT = new Actor("owner-1", false);

    private final InMemoryQueue queue = new InMemoryQueue();
    private final InMemoryAudit audit = new InMemoryAudit();
    private final FulfillmentQueueService service = new FulfillmentQueueService(queue, audit, CLOCK);

    /**
     * Fails if a merchant can read the platform's backlog. A seller who could
     * read it would learn every shop's failures, and the queue is the
     * platform's operational view.
     */
    @Test
    void onlyAnOperatorReadsTheQueue() {
        queue.put(unit(1L, "FAILED", 1L));

        assertThrows(ForbiddenException.class, () -> service.backlog(MERCHANT, null, 100));
        assertThrows(ForbiddenException.class, () -> service.unit(MERCHANT, 1L));
        assertEquals(1, service.backlog(OPERATOR, null, 100).size());
    }

    /**
     * Fails if the default queue includes resolved units. A delivered grant is
     * not work; showing it would bury the rows that are.
     */
    @Test
    void theDefaultQueueIsUnresolvedUnitsOnly() {
        queue.put(unit(1L, "FAILED", 1L));
        queue.put(unit(2L, "RESULT_UNKNOWN", 1L));
        queue.put(unit(3L, "DELIVERED", 1L));
        queue.put(unit(4L, "SHIPPED", 1L));

        List<Long> ids = service.backlog(OPERATOR, null, 100).stream()
                .map(FulfillmentUnit::taskId).toList();

        assertEquals(List.of(1L, 2L), ids);
    }

    /** Fails if a named state is not honoured; the screen filters by it. */
    @Test
    void aNamedStateNarrowsTheQueue() {
        queue.put(unit(1L, "FAILED", 1L));
        queue.put(unit(2L, "RESULT_UNKNOWN", 1L));

        assertEquals(List.of(1L), service.backlog(OPERATOR, "FAILED", 100).stream()
                .map(FulfillmentUnit::taskId).toList());
    }

    /**
     * Fails if a typo in the state filter answers "nothing waiting". An unknown
     * state is a bad request, and an empty list would hide the backlog behind a
     * misspelling.
     */
    @Test
    void anUnknownStateIsRefused() {
        assertThrows(IllegalArgumentException.class, () -> service.backlog(OPERATOR, "FAILD", 100));
    }

    /** Fails if an operator cannot revive a failed unit — the whole point. */
    @Test
    void anOperatorRevivesAFailedUnit() {
        queue.put(unit(7L, "FAILED", 4L));

        FulfillmentUnit revived = service.retry(OPERATOR, 7L, 4L);

        assertEquals("READY", revived.state());
        assertEquals(0, revived.attempts(), "a retry is a fresh budget, not the old count");
        assertEquals(5L, revived.version());
    }

    /**
     * Fails if a stale retry overwrites a newer state. Two operators on one row
     * must not both revive it, and the second must see that its screen is old.
     */
    @Test
    void aStaleRetryIsAConflict() {
        queue.put(unit(7L, "FAILED", 4L));

        assertThrows(OptimisticLockException.class, () -> service.retry(OPERATOR, 7L, 3L));
        assertEquals("FAILED", queue.find(7L).orElseThrow().state());
    }

    /**
     * Fails if a resolved unit can be reopened. A delivered grant must not be
     * re-queued: the retry would be a second attempt at money already moved.
     */
    @Test
    void aResolvedUnitCannotBeRetried() {
        queue.put(unit(7L, "DELIVERED", 1L));
        queue.put(unit(8L, "EXECUTING", 1L));

        assertThrows(IllegalStateException.class, () -> service.retry(OPERATOR, 7L, 1L));
        assertThrows(IllegalStateException.class, () -> service.retry(OPERATOR, 8L, 1L));
    }

    /** Fails if an unknown id is served as something else. */
    @Test
    void anUnknownUnitIsMissing() {
        assertThrows(NoSuchElementException.class, () -> service.unit(OPERATOR, 99L));
        assertThrows(NoSuchElementException.class, () -> service.retry(OPERATOR, 99L, 1L));
    }

    /**
     * Fails if a retry leaves no trace. A second attempt at a grant or a
     * shipment must be explainable later, and the audit entry is the record of
     * who asked for it.
     */
    @Test
    void aRetryIsAudited() {
        queue.put(unit(7L, "FAILED", 4L));

        service.retry(OPERATOR, 7L, 4L);

        assertEquals(1, audit.entries.size());
        AuditTrail.Entry entry = audit.entries.get(0);
        assertEquals("operator-1", entry.actorSubjectId());
        assertEquals("fulfillment", entry.objectType());
        assertEquals(7L, entry.objectId());
        assertEquals("fulfillment.retry", entry.action());
        assertTrue(entry.detail().contains("FAILED"));
        assertTrue(entry.detail().contains("version=4"));
    }

    /** Fails if a merchant can revive a unit. Retrying is the platform's call. */
    @Test
    void aMerchantCannotRetry() {
        queue.put(unit(7L, "FAILED", 4L));

        assertThrows(ForbiddenException.class, () -> service.retry(MERCHANT, 7L, 4L));
        assertEquals("FAILED", queue.find(7L).orElseThrow().state());
        assertEquals(0, audit.entries.size(), "a refused retry records nothing");
    }

    /**
     * Fails if the limit is unbounded. An operator asks for a page, not the
     * whole table; the queue grows with every failure.
     */
    @Test
    void thePageSizeIsBounded() {
        queue.lastLimit = -1;
        service.backlog(OPERATOR, null, 10_000);
        assertEquals(500, queue.lastLimit);
        service.backlog(OPERATOR, null, 0);
        assertEquals(100, queue.lastLimit);
    }

    // ---- fixtures ----

    private static FulfillmentUnit unit(long taskId, String state, long version) {
        return new FulfillmentUnit(taskId, 1L, 100L + taskId, 10L + taskId, "AI_CREDIT", 1L, 1990L,
                state, 3, version, CLOCK.instant(), null, null, "boom", null);
    }

    static final class InMemoryQueue implements FulfillmentQueueRepository {
        private final Map<Long, FulfillmentUnit> units = new HashMap<>();
        int lastLimit = -1;

        void put(FulfillmentUnit unit) {
            units.put(unit.taskId(), unit);
        }

        @Override
        public List<FulfillmentUnit> queue(String state, int limit) {
            lastLimit = limit;
            return units.values().stream()
                    .filter(u -> state == null
                            ? !List.of("DELIVERED", "SHIPPED", "CANCELLED").contains(u.state())
                            : u.state().equals(state))
                    .sorted((a, b) -> Long.compare(a.taskId(), b.taskId()))
                    .limit(limit)
                    .toList();
        }

        @Override
        public Optional<FulfillmentUnit> find(long taskId) {
            return Optional.ofNullable(units.get(taskId));
        }

        @Override
        public boolean reopen(long taskId, long expectedVersion, Instant now) {
            FulfillmentUnit current = units.get(taskId);
            if (current == null || current.version() != expectedVersion || !current.retryable()) {
                return false;
            }
            units.put(taskId, new FulfillmentUnit(current.taskId(), current.groupId(),
                    current.orderId(), current.lineId(), current.kind(), current.quantity(),
                    current.amountCents(), "READY", 0, current.version() + 1, now,
                    null, null, current.lastError(), current.shipmentRef()));
            return true;
        }
    }

    static final class InMemoryAudit implements AuditTrail {
        final List<Entry> entries = new ArrayList<>();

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
    }
}
