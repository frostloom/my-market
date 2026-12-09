package com.frostloom.market.trade.seckill;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.merchant.Actor;
import com.frostloom.market.merchant.ForbiddenException;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;
import java.util.NoSuchElementException;
import java.util.Optional;
import org.junit.jupiter.api.Test;

/**
 * The platform's seckill view.
 *
 * <p>Three questions an operator has during a campaign: how much of each
 * allocation is still sellable, which reservations became orders, and which
 * messages the consumer refused. The one command is the campaign end, which
 * returns the unsold remainder to ordinary stock — it existed in the consumer
 * but had no way in.
 *
 * <p>All four are the platform's: a merchant who could close a campaign would
 * move stock between ledgers, and a merchant who could read the poison log would
 * see every shop's failed commands.
 *
 * <p>Each test names the production change that would make it fail.
 */
class SeckillOperationsServiceTest {

    private static final Clock CLOCK =
            Clock.fixed(Instant.parse("2026-12-09T10:00:00Z"), ZoneOffset.UTC);
    private static final Actor OPERATOR = new Actor("operator-1", true);
    private static final Actor MERCHANT = new Actor("owner-1", false);

    private final FakeSeckill orders = new FakeSeckill();
    private final InMemoryOps ops = new InMemoryOps();
    private final InMemoryAudit audit = new InMemoryAudit();
    private final SeckillOperationsService service = new SeckillOperationsService(
            ops, orders, new SeckillOrderConsumer(orders), audit, CLOCK);

    /**
     * Fails if a merchant can read the campaign dashboard. The allocations are
     * the platform's stock split, not a seller's.
     */
    @Test
    void onlyAnOperatorReadsTheCampaigns() {
        ops.campaigns.add(campaign(1L));

        assertThrows(ForbiddenException.class, () -> service.campaigns(MERCHANT, null, 100));
        assertThrows(ForbiddenException.class, () -> service.reservations(MERCHANT, 1L, 100));
        assertThrows(ForbiddenException.class, () -> service.poison(MERCHANT, 100));
        assertEquals(1, service.campaigns(OPERATOR, null, 100).size());
    }

    /** Fails if the activity filter is not passed through. */
    @Test
    void theActivityFilterIsPassedThrough() {
        service.campaigns(OPERATOR, 9101L, 100);
        assertEquals(9101L, ops.lastActivity);
    }

    /**
     * Fails if a merchant can end a campaign. Closing moves unsold units from
     * the campaign bucket back to ordinary stock; that is the platform's
     * decision about its own inventory.
     */
    @Test
    void onlyAnOperatorClosesACampaign() {
        orders.allocation = new SeckillOrderRepository.Allocation(1L, 5L, 10L, 2L, 9101L);

        assertThrows(ForbiddenException.class, () -> service.close(MERCHANT, 1L, 9101L));
        assertEquals(0, orders.closeCalls);
        assertEquals(0, audit.entries.size());
    }

    /**
     * Fails if closing a campaign does not reach the consumer's remainder
     * return. This is the command that had no route; a service that answered
     * without calling it would leave the stock stranded in the campaign bucket.
     */
    @Test
    void closingReturnsTheRemainder() {
        orders.allocation = new SeckillOrderRepository.Allocation(1L, 5L, 10L, 2L, 9101L);
        orders.remainder = 8L;

        SeckillOperationsService.CloseResult result = service.close(OPERATOR, 1L, 9101L);

        assertEquals(1, orders.closeCalls);
        assertEquals(9101L, orders.closedActivity);
        assertEquals(8L, result.returnedQuantity());
    }

    /**
     * Fails if a close leaves no trace. Moving stock between ledgers must be
     * explainable later, and the audit entry is the record of who asked.
     */
    @Test
    void aCloseIsAudited() {
        orders.allocation = new SeckillOrderRepository.Allocation(1L, 5L, 10L, 2L, 9101L);
        orders.remainder = 8L;

        service.close(OPERATOR, 1L, 9101L);

        assertEquals(1, audit.entries.size());
        AuditTrail.Entry entry = audit.entries.get(0);
        assertEquals("operator-1", entry.actorSubjectId());
        assertEquals("seckill", entry.objectType());
        assertEquals(1L, entry.objectId());
        assertEquals("seckill.close", entry.action());
        assertEquals("activity=9101 returned=8", entry.detail());
    }

    /**
     * Fails if an unknown allocation is closed as if it existed. The caller
     * asked to end a specific campaign; answering success would hide a typo.
     */
    @Test
    void anUnknownAllocationIsMissing() {
        assertThrows(NoSuchElementException.class, () -> service.close(OPERATOR, 99L, 9101L));
        assertEquals(0, audit.entries.size());
    }

    /**
     * Fails if a close names the wrong activity. The allocation belongs to one
     * campaign; closing it under another id would return stock that campaign
     * still needs.
     */
    @Test
    void aCloseForTheWrongActivityIsRefused() {
        orders.allocation = new SeckillOrderRepository.Allocation(1L, 5L, 10L, 2L, 9101L);

        assertThrows(IllegalStateException.class, () -> service.close(OPERATOR, 1L, 9999L));
        assertEquals(0, orders.closeCalls);
    }

    /** Fails if the pages are unbounded; a campaign can produce many rows. */
    @Test
    void thePageSizeIsBounded() {
        ops.lastLimit = -1;
        service.campaigns(OPERATOR, null, 10_000);
        assertEquals(500, ops.lastLimit);
        service.reservations(OPERATOR, 1L, 0);
        assertEquals(100, ops.lastLimit);
    }

    // ---- fixtures ----

    private static SeckillOperationsRepository.Campaign campaign(long allocationId) {
        return new SeckillOperationsRepository.Campaign(allocationId, 5L, 9101L, "campaign-1",
                10L, 2L, 0L, 8L, 3L, 0L);
    }

    static final class InMemoryOps implements SeckillOperationsRepository {
        final List<Campaign> campaigns = new ArrayList<>();
        final List<Reservation> reservations = new ArrayList<>();
        final List<PoisonMessage> poison = new ArrayList<>();
        Long lastActivity = null;
        int lastLimit = -1;

        @Override
        public List<Campaign> campaigns(Long activityId, int limit) {
            lastActivity = activityId;
            lastLimit = limit;
            return campaigns;
        }

        @Override
        public List<Reservation> reservations(long allocationId, int limit) {
            lastLimit = limit;
            return reservations;
        }

        @Override
        public List<PoisonMessage> poison(int limit) {
            lastLimit = limit;
            return poison;
        }
    }

    static final class FakeSeckill implements SeckillOrderRepository {
        Allocation allocation;
        long remainder = 0;
        int closeCalls = 0;
        long closedActivity = 0;

        @Override
        public Optional<Allocation> findAllocation(long allocationId) {
            return allocation != null && allocation.allocationId() == allocationId
                    ? Optional.of(allocation) : Optional.empty();
        }

        @Override
        public Optional<Long> findOrder(String reservationId) {
            return Optional.empty();
        }

        @Override
        public Optional<Long> allocationOf(String reservationId) {
            return Optional.empty();
        }

        @Override
        public long quantityOf(String reservationId) {
            return 0;
        }

        @Override
        public long reserveAndInsert(String reservationId, long allocationId, long quantity,
                long seckillPriceCents, long ordinaryPriceCents, long promotionVersion,
                long acceptedAtMillis) {
            throw new UnsupportedOperationException();
        }

        @Override
        public boolean markReleased(String reservationId, long allocationId, long quantity) {
            return false;
        }

        @Override
        public boolean isReleased(String reservationId) {
            return false;
        }

        @Override
        public long returnRemainder(long allocationId) {
            closeCalls++;
            closedActivity = allocation == null ? 0 : allocation.activityId();
            return remainder;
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
